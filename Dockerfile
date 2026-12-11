# Both base images are pinned by the digest of their multi-platform index, so
# that a build does not depend on where a tag points on that day: Docker uses
# the digest, and the tag in front of it only says which image that is.
# Dependabot proposes newer digests (.github/dependabot.yml). For the same
# reason there is no syntax directive on the first line, which would fetch a
# Dockerfile frontend by tag: the frontend built into Docker handles
# everything used here.

# The image is built with the Go of this image (GOTOOLCHAIN=local below), not
# with the Go of the release archives (.github/release-go-version): a newer
# digest is how it gets a newer patch release of Go.
FROM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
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
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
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
