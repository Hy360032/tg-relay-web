"""Container health check: accept HTTPS (with the local self-signed cert) or plain HTTP."""

import ssl
import urllib.request


def main():
    try:
        urllib.request.urlopen("https://127.0.0.1:8080/healthz", context=ssl._create_unverified_context(), timeout=3).close()
        return 0
    except Exception:
        try:
            urllib.request.urlopen("http://127.0.0.1:8080/healthz", timeout=3).close()
            return 0
        except Exception:
            return 1


if __name__ == "__main__":
    raise SystemExit(main())
