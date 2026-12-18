# Go 版云递：多阶段构建，最终镜像是单个静态二进制（scratch，无 shell）。
FROM golang:1.27-alpine AS build
ARG APP_COMMIT=
ENV CGO_ENABLED=0 GOOS=linux
WORKDIR /src
RUN apk add --no-cache ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . ./
RUN go build -p 1 -trimpath -ldflags "-s -w -X main.appCommit=${APP_COMMIT}" -o /out/yundi . \
    && mkdir -p /out/data && chown 10001:10001 /out/data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/yundi /app/yundi
COPY --from=build --chown=10001:10001 /out/data /data
COPY --from=build /src/static /app/static
WORKDIR /app
ENV DATABASE=/data/tasks.db
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/app/yundi", "healthcheck"]
ENTRYPOINT ["/app/yundi"]
