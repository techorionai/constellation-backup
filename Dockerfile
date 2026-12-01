FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/constellation-backup ./cmd/constellation-backup

# The runtime image has pg_dump and pg_restore. Their major version must be the
# same as the major version of the server, or newer (decision D3).
FROM postgres:18.7-alpine@sha256:0115267ab5a509022df9319c77be365cef335adb71556c75f60f5360ee247e71
COPY --from=build /out/constellation-backup /constellation-backup
RUN mkdir -p /var/lib/constellation-backup /etc/constellation-backup \
    && chown 65532:65532 /var/lib/constellation-backup \
    && chmod 0700 /var/lib/constellation-backup
USER 65532:65532
ENTRYPOINT ["/constellation-backup"]
CMD []
