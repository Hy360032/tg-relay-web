//go:build !windows

package main

import (
	"crypto/rand"
	"errors"
	"os"
	"syscall"
)

const appUID = 10001

func keyPath() string {
	if v := os.Getenv("RELAY_KEY_FILE"); v != "" {
		return v
	}
	return "/keys/relay.key"
}

// ensureKeyFile mirrors entrypoint.py: create a 32-byte key once, chown it to
// the app uid, and require 0400/0600.
func ensureKeyFile() error {
	p := keyPath()
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		old := syscall.Umask(0o177)
		f, e := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
		syscall.Umask(old)
		if e != nil {
			return e
		}
		buf := make([]byte, 32)
		if _, e = rand.Read(buf); e != nil {
			f.Close()
			return e
		}
		if _, e = f.Write(buf); e != nil {
			f.Close()
			return e
		}
		if e = f.Chown(appUID, appUID); e != nil {
			f.Close()
			return e
		}
		_ = f.Sync()
		f.Close()
		info, err = os.Lstat(p)
		if err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != 32 {
		return errors.New("invalid key file")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if int(st.Uid) != appUID {
			return errors.New("invalid key file")
		}
	}
	mode := info.Mode().Perm()
	if mode != 0o400 && mode != 0o600 {
		return errors.New("invalid key file")
	}
	return nil
}

func dropPrivileges() error {
	if err := syscall.Setgroups([]int{}); err != nil {
		return err
	}
	if err := syscall.Setgid(appUID); err != nil {
		return err
	}
	return syscall.Setuid(appUID)
}
