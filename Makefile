# tgmcp build tasks. `make build` leaves the binary in bin/tgmcp;
# `make release VERSION=v0.1.0` builds the release archives into dist/.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/lubluniky/tgmcp-one/internal/cli.Version=$(VERSION)

# Build and test with the installed Go toolchain instead of downloading
# another one: it must be Go 1.26 or newer (the "go" line of go.mod).
export GOTOOLCHAIN ?= local

.PHONY: build test vet release run dev clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/tgmcp ./cmd/tgmcp

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

# The release archives and SHA256SUMS for every platform, in dist/ (see
# scripts/build-release.sh). Pass VERSION explicitly outside a git checkout.
# The script does not use the installed Go, but the exact toolchain named in
# .github/release-go-version, which the go command downloads if needed. This
# target is for trying the build: a release is published by pushing its tag,
# and only the release workflow can attest the files.
release:
	$(if $(filter dev,$(VERSION)),$(error set VERSION, e.g. make release VERSION=v0.1.0))
	scripts/build-release.sh '$(VERSION)'

# Run the daemon in the foreground on the default data directory (~/.tgmcp).
run: build
	bin/tgmcp serve

# Run the daemon offline, with fake Telegram accounts, on ./.tgmcp: for UI and
# client development. Nothing is sent to Telegram.
dev: build
	TGMCP_FAKE=1 bin/tgmcp serve --data-dir .tgmcp

clean:
	rm -rf bin dist
