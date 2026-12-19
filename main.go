package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func init() {
	if v := strings.TrimSpace(os.Getenv("APP_COMMIT")); v != "" {
		appCommit = v
	}
	if len(appCommit) > 7 {
		appCommit = appCommit[:7]
	}
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(runHealthcheck())
		case "reset-admin":
			os.Exit(runResetAdmin())
		case "version":
			fmt.Println(AppVersion, appCommit)
			return
		}
	}
	runServer()
}

func runHealthcheck() int {
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if resp, err := client.Get("https://127.0.0.1:8080/healthz"); err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return 0
		}
	}
	client2 := &http.Client{Timeout: 3 * time.Second}
	if resp, err := client2.Get("http://127.0.0.1:8080/healthz"); err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return 0
		}
	}
	return 1
}

func runResetAdmin() int {
	dbPath := os.Getenv("DATABASE")
	if dbPath == "" {
		dbPath = "tasks.db"
	}
	db, err := openDatabase(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法打开数据库")
		return 1
	}
	defer db.Close()
	username := SavedUsername(db)
	info, _ := os.Stdin.Stat()
	if (info.Mode() & os.ModeCharDevice) != 0 {
		fmt.Printf("用户名（回车保留 %s）：", username)
		var line string
		fmt.Fscanln(os.Stdin, &line)
		line = strings.TrimSpace(line)
		if line != "" {
			username = line
		}
		fmt.Print("新密码：")
		password := readLine(os.Stdin)
		fmt.Print("再次输入新密码：")
		again := readLine(os.Stdin)
		if password != again {
			fmt.Fprintln(os.Stderr, "两次输入的密码不一致")
			return 1
		}
		if err := ResetAccount(db, username, password); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
	} else {
		password := readLine(os.Stdin)
		if err := ResetAccount(db, username, password); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
	}
	fmt.Println("管理员账号已更新，请在浏览器重新登录。")
	return 0
}

func readLine(r io.Reader) string {
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if buf[0] == '\n' {
				break
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			break
		}
	}
	return strings.TrimSuffix(b.String(), "\r")
}

func runServer() {
	if os.Geteuid() == 0 {
		if err := ensureKeyFile(); err != nil {
			fmt.Fprintln(os.Stderr, "invalid key file")
			os.Exit(1)
		}
		if err := dropPrivileges(); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
	}
	database := os.Getenv("DATABASE")
	if database == "" {
		database = "tasks.db"
	}
	svc, err := NewService(database)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start failed:", err.Error())
		os.Exit(1)
	}
	auth, err := NewAdminAuth(svc.db)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	svc.Restore(context.Background())
	app := NewApp(svc, auth)
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "0.0.0.0:8080"
	}
	srv := &http.Server{Addr: addr, Handler: app}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		svc.Close()
	}()
	cert, key := "/tls/cert.pem", "/tls/key.pem"
	if fileExists(cert) && fileExists(key) {
		// Load the key pair on every handshake, so acme.sh renewals go live
		// without restarting the container.
		srv.TLSConfig = &tls.Config{
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				pair, err := tls.LoadX509KeyPair(cert, key)
				return &pair, err
			},
		}
		err = srv.ListenAndServeTLS("", "")
	} else {
		err = srv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "server error:", err.Error())
		os.Exit(1)
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
