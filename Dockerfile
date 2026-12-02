# Modified by Kestrel contributors, 2026: pinned builder image, non-root runtime user.

# Build the go application into a binary
# The builder image is pinned to a patched Go release by digest (golang:1.27.4-alpine); update both together
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
RUN apk --update add ca-certificates
# Directory for the sqlite database, owned by the unprivileged runtime user, so that a volume mounted at /data is
# writable (Docker initializes new named volumes with the ownership of the directory in the image)
RUN mkdir -p /data-dir /tmp-dir && chown 65534:65534 /data-dir && chmod 1777 /tmp-dir
WORKDIR /app
COPY . ./
RUN go mod tidy -diff
RUN CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -o gatus .

# Run Tests inside docker image if you don't have a configured go environment
#RUN apk update && apk add --virtual build-dependencies build-base gcc
#RUN go test ./... -mod vendor

# Run the binary on an empty container
FROM scratch
COPY --from=builder /app/gatus .
COPY --from=builder /app/config.yaml ./config/config.yaml
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder --chown=65534:65534 /data-dir /data
# Temporary files (e.g. of sqlite), since the root directory is not writable by the runtime user
COPY --from=builder /tmp-dir /tmp
# Run as an unprivileged user (nobody)
USER 65534:65534
ENV GATUS_CONFIG_PATH=""
ENV GATUS_LOG_LEVEL="INFO"
ENV PORT="8080"
EXPOSE ${PORT}
ENTRYPOINT ["/gatus"]
