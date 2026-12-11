# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath \
        -ldflags "-s -w -X github.com/lubluniky/tgmcp-one/internal/cli.Version=${VERSION}" \
        -o /out/tgmcp ./cmd/tgmcp \
    && mkdir /out/data

# A static binary on an image without a shell, running as an unprivileged user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tgmcp /usr/local/bin/tgmcp
# The data directory holds the Telegram sessions: owned by the user, private.
COPY --from=build --chown=65532:65532 --chmod=0700 /out/data /data
ENV TGMCP_HOME=/data
USER 65532:65532
VOLUME /data
EXPOSE 8484
# `tgmcp status` exits with 0 only if the daemon answers.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/tgmcp", "status"]
ENTRYPOINT ["/usr/local/bin/tgmcp"]
# Inside a container the daemon must listen on all interfaces to be reachable
# through a published port. Publish that port on 127.0.0.1 only, or put a
# reverse proxy with TLS in front of it: see docker-compose.yml.
CMD ["serve", "--no-browser", "--listen", "0.0.0.0:8484"]
