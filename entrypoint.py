"""Container entrypoint: ensure the credential key exists, then drop privileges."""

import os
import stat
import sys

KEY_PATH = os.environ.get("RELAY_KEY_FILE", "/keys/relay.key")
APP_UID = 10001


def ensure_key():
    try:
        info = os.lstat(KEY_PATH)
    except FileNotFoundError:
        os.umask(0o177)
        fd = os.open(KEY_PATH, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o400)
        try:
            if os.write(fd, os.urandom(32)) != 32:
                raise RuntimeError("key write failed")
            os.fchown(fd, APP_UID, APP_UID)
            os.fsync(fd)
        finally:
            os.close(fd)
        info = os.lstat(KEY_PATH)
    if (not stat.S_ISREG(info.st_mode) or info.st_size != 32
            or info.st_uid != APP_UID
            or stat.S_IMODE(info.st_mode) not in (0o400, 0o600)):
        raise RuntimeError("invalid key file")


def main():
    if os.geteuid() == 0:
        ensure_key()
        os.setgroups([])
        os.setgid(APP_UID)
        os.setuid(APP_UID)
    args = sys.argv[1:]
    if args and os.path.basename(args[0]) in ("python", "python3"):
        args = args[1:]
    if os.path.exists("/tls/cert.pem") and os.path.exists("/tls/key.pem"):
        args += ["--ssl-keyfile", "/tls/key.pem", "--ssl-certfile", "/tls/cert.pem"]
    os.execvp(sys.executable, [sys.executable, *args])


if __name__ == "__main__":
    main()
