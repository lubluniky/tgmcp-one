#!/usr/bin/env bash
# Build the release archives of tgmcp into dist/.
#
#   scripts/build-release.sh v0.1.0
#   VERSION=v0.1.0 scripts/build-release.sh
#
# Without a version it uses `git describe` when the tree is a git checkout,
# and refuses to build otherwise.
#
# The archives are built with one exact Go toolchain, the one named in
# .github/release-go-version, whatever Go is installed and whatever
# GOTOOLCHAIN says: the `go` on PATH downloads that toolchain when it is
# another version, and checks it against the Go checksum database. The
# release workflow tests with the same toolchain and checks it for known
# vulnerabilities first; to move to a newer Go, change that file. The other
# Go variables of the environment are respected.
#
# Archives built by hand have no attestation: publish a release by pushing
# its tag (.github/workflows/release.yml), not from here.
#
# Output (the names install.sh, install.ps1 and the release workflow rely on):
#   dist/tgmcp_{linux,darwin,windows}_{amd64,arm64}.{tar.gz,zip}
#   dist/SHA256SUMS
# Each archive holds the binary (tgmcp or tgmcp.exe) at its root, plus
# README.md and LICENSE when they exist.
set -euo pipefail

TARGETS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"
PKG=./cmd/tgmcp
VERSION_VAR=github.com/lubluniky/tgmcp-one/internal/cli.Version

die() {
	echo "build-release: $*" >&2
	exit 1
}

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

version=${1:-${VERSION:-}}
if [ -z "$version" ] && command -v git >/dev/null 2>&1 && git rev-parse --git-dir >/dev/null 2>&1; then
	version=$(git describe --tags --always --dirty)
fi
[ -n "$version" ] || die "no version: pass it as the first argument (e.g. v0.1.0) or set VERSION"
case $version in
*[!A-Za-z0-9._+-]*) die "invalid version '$version': use letters, digits and . _ + - only" ;;
esac

command -v go >/dev/null 2>&1 || die "go is not on PATH"
go_version=$(tr -d '[:space:]' <.github/release-go-version) || die "cannot read .github/release-go-version"
[[ $go_version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
	die ".github/release-go-version must hold an exact Go version like 1.27.5, not '$go_version'"
export GOTOOLCHAIN=go$go_version
# A go command from before Go 1.21 does not know GOTOOLCHAIN and would build
# with itself.
go_running=$(go env GOVERSION) || die "the go on PATH cannot run $GOTOOLCHAIN"
[ "$go_running" = "$GOTOOLCHAIN" ] || die "the go on PATH is $go_running and did not switch to $GOTOOLCHAIN"
command -v zip >/dev/null 2>&1 || die "zip is not installed (needed for the Windows archives)"
if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$@"; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$@"; }
else
	die "neither sha256sum nor shasum is installed"
fi

# Owner and group in the tar archives: root, whichever tar this is. The
# version is not piped into grep -q: under pipefail a tar that is still
# writing when grep has seen enough would count as "not GNU tar".
case $(tar --version 2>/dev/null) in
*'GNU tar'*) tar_owner=(--owner=0 --group=0 --numeric-owner) ;;
*) tar_owner=(--uid 0 --gid 0 --uname root --gname root) ;;
esac
# macOS tar would add ._* files with extended attributes.
export COPYFILE_DISABLE=1

echo "tgmcp $version with $(go version)"

dist=$root/dist
rm -rf "$dist"
mkdir -p "$dist"
stage=$(mktemp -d "${TMPDIR:-/tmp}/tgmcp-release.XXXXXX")
trap 'rm -rf "$stage"' EXIT

# Copy README.md and LICENSE once, so every archive gets the same files.
mkdir "$stage/extras"
extras=()
for f in README.md LICENSE site/commands-agent.txt site/commands.example.json site/t3-hook.py; do
	if [ -f "$f" ]; then
		cp "$f" "$stage/extras/"
		extras+=("$stage/extras/$(basename "$f")")
	fi
done

for target in $TARGETS; do
	goos=${target%/*}
	goarch=${target#*/}
	name=tgmcp_${goos}_${goarch}
	bin=tgmcp
	[ "$goos" = windows ] && bin=tgmcp.exe

	dir=$stage/$name
	mkdir -p "$dir"
	echo "  $goos/$goarch"
	CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch go build -trimpath \
		-ldflags "-s -w -X $VERSION_VAR=$version" \
		-o "$dir/$bin" "$PKG"
	if [ ${#extras[@]} -gt 0 ]; then
		cp "${extras[@]}" "$dir/"
	fi
	chmod 0755 "$dir/$bin"

	files=("$bin")
	for f in ${extras[@]+"${extras[@]}"}; do
		files+=("$(basename "$f")")
	done
	if [ "$goos" = windows ]; then
		(cd "$dir" && zip -q -X "$dist/$name.zip" "${files[@]}")
	else
		(cd "$dir" && tar "${tar_owner[@]}" -czf "$dist/$name.tar.gz" "${files[@]}")
	fi
done

(cd "$dist" && sha256 tgmcp_* >SHA256SUMS)

echo "dist/:"
(cd "$dist" && ls -l)
