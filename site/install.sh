#!/bin/sh
# Install tgmcp on Linux or macOS:
#
#   curl -fsSL https://tgmcp.one/install.sh | sh
#
# Downloads the release archive for this system from GitHub Releases, checks it
# against the release's SHA256SUMS and installs the binary into ~/.local/bin.
# No sudo. If tgmcp is already installed there, its daemon is stopped with the
# old binary before the binary is replaced.
#
# Environment:
#   TGMCP_VERSION           release to install, e.g. v0.1.0 (default: the latest)
#   TGMCP_INSTALL_DIR       where to put the binary (default: ~/.local/bin)
#   TGMCP_INSTALL_BASE_URL  download the files from <URL>/<asset> instead of
#                           GitHub Releases (mirrors, testing)
#
# Everything is inside main(), called on the last line: a truncated download
# runs nothing.

main() {
	set -u

	REPO_URL=https://github.com/lubluniky/tgmcp-one
	AGENT_URL=https://tgmcp.one/agent.txt

	setup_colors

	# System and asset.
	tg_os=$(uname -s 2>/dev/null || echo unknown)
	case $tg_os in
	Linux) tg_os=linux ;;
	Darwin) tg_os=darwin ;;
	MINGW* | MSYS* | CYGWIN* | Windows_NT)
		die "this script is for Linux and macOS. On Windows, run in PowerShell:
    irm https://tgmcp.one/install.ps1 | iex" ;;
	*) die "unsupported operating system: $tg_os. tgmcp is built for Linux, macOS and Windows; see $REPO_URL" ;;
	esac

	tg_arch=$(uname -m 2>/dev/null || echo unknown)
	case $tg_arch in
	x86_64 | amd64) tg_arch=amd64 ;;
	aarch64 | arm64 | armv8*) tg_arch=arm64 ;;
	*) die "unsupported processor architecture: $tg_arch. tgmcp is built for amd64 (x86_64) and arm64; see $REPO_URL" ;;
	esac
	# A shell running under Rosetta reports x86_64 on Apple silicon.
	if [ "$tg_os" = darwin ] && [ "$tg_arch" = amd64 ] &&
		[ "$(sysctl -n sysctl.proc_translated 2>/dev/null)" = 1 ]; then
		tg_arch=arm64
	fi
	tg_asset=tgmcp_${tg_os}_${tg_arch}.tar.gz

	# Where to download from.
	tg_version=${TGMCP_VERSION:-}
	case $tg_version in
	[0-9]*) tg_version=v$tg_version ;;
	esac
	if [ -n "${TGMCP_INSTALL_BASE_URL:-}" ]; then
		tg_base=${TGMCP_INSTALL_BASE_URL%/}
	elif [ -n "$tg_version" ]; then
		tg_base=$REPO_URL/releases/download/$tg_version
	else
		tg_base=$REPO_URL/releases/latest/download
	fi

	# Where to install.
	if [ -n "${TGMCP_INSTALL_DIR:-}" ]; then
		tg_dir=$TGMCP_INSTALL_DIR
	elif [ -n "${HOME:-}" ]; then
		tg_dir=$HOME/.local/bin
	else
		die "HOME is not set; set TGMCP_INSTALL_DIR to the directory to install into"
	fi
	tg_dir=${tg_dir%/}
	[ -n "$tg_dir" ] || die "TGMCP_INSTALL_DIR must not be /"
	tg_dest=$tg_dir/tgmcp

	# Tools.
	if command -v curl >/dev/null 2>&1; then
		tg_downloader=curl
	elif command -v wget >/dev/null 2>&1; then
		tg_downloader=wget
	else
		die "neither curl nor wget is installed; install one of them and run this again"
	fi
	if command -v sha256sum >/dev/null 2>&1; then
		tg_sha=sha256sum
	elif command -v shasum >/dev/null 2>&1; then
		tg_sha=shasum
	else
		die "neither sha256sum nor shasum is installed, so the download cannot be verified; install one of them (coreutils or perl) and run this again"
	fi
	command -v tar >/dev/null 2>&1 || die "tar is not installed"

	if [ -n "${TGMCP_INSTALL_BASE_URL:-}" ]; then
		say "Installing tgmcp for $tg_os/$tg_arch from $tg_base into $tg_dir"
	else
		say "Installing tgmcp ${tg_version:-(latest)} for $tg_os/$tg_arch into $tg_dir"
	fi

	# Download and verify.
	tg_tmp=$(mktemp -d 2>/dev/null || mktemp -d -t tgmcp)
	[ -n "$tg_tmp" ] && [ -d "$tg_tmp" ] || die "cannot create a temporary directory"
	tg_staged=
	trap cleanup EXIT
	trap 'cleanup; exit 130' INT
	trap 'cleanup; exit 143' TERM
	trap 'cleanup; exit 129' HUP

	download "$tg_base/$tg_asset" "$tg_tmp/$tg_asset"
	download "$tg_base/SHA256SUMS" "$tg_tmp/SHA256SUMS"

	tg_want=$(awk -v f="$tg_asset" '$2 == f || $2 == "*" f { print tolower($1); exit }' "$tg_tmp/SHA256SUMS")
	case $tg_want in
	"") die "SHA256SUMS has no entry for $tg_asset" ;;
	*[!0-9a-f]*) die "SHA256SUMS has a malformed entry for $tg_asset" ;;
	esac
	[ ${#tg_want} -eq 64 ] || die "SHA256SUMS has a malformed entry for $tg_asset"
	if [ "$tg_sha" = sha256sum ]; then
		tg_got=$(sha256sum "$tg_tmp/$tg_asset" | awk '{ print tolower($1) }')
	else
		tg_got=$(shasum -a 256 "$tg_tmp/$tg_asset" | awk '{ print tolower($1) }')
	fi
	[ "$tg_got" = "$tg_want" ] ||
		die "checksum mismatch for $tg_asset: expected $tg_want, got ${tg_got:-nothing}. Nothing was installed."
	say "Checksum verified."

	mkdir "$tg_tmp/x" || die "cannot create a temporary directory"
	tar -xzf "$tg_tmp/$tg_asset" -C "$tg_tmp/x" tgmcp </dev/null ||
		die "cannot extract tgmcp from $tg_asset"
	[ -f "$tg_tmp/x/tgmcp" ] && [ ! -L "$tg_tmp/x/tgmcp" ] ||
		die "$tg_asset does not contain the tgmcp binary"

	# Stage the new binary next to the destination, so that the final step is
	# a rename on the same file system, and check that it runs here.
	mkdir -p "$tg_dir" || die "cannot create $tg_dir"
	[ -d "$tg_dir" ] && [ -w "$tg_dir" ] || die "$tg_dir is not a writable directory"
	tg_staged=$tg_dir/.tgmcp.new.$$
	cp "$tg_tmp/x/tgmcp" "$tg_staged" || die "cannot write to $tg_dir"
	chmod 0755 "$tg_staged" || die "cannot make $tg_staged executable"
	tg_new_version=$("$tg_staged" version </dev/null 2>/dev/null) ||
		die "the downloaded binary does not run on this system (is $tg_dir on a noexec file system?). Nothing was installed."

	# Stop the daemon of the binary being replaced, with that binary: a newer
	# command line does not stop a daemon of an older version. Only the binary
	# at the destination is used, never one found through PATH.
	if [ -e "$tg_dest" ] || [ -L "$tg_dest" ]; then
		[ -d "$tg_dest" ] && die "$tg_dest is a directory"
		if [ -x "$tg_dest" ]; then
			say "Stopping the daemon of the installed tgmcp..."
			if "$tg_dest" stop </dev/null; then
				:
			else
				warn "could not stop the daemon with $tg_dest; if an old tgmcp daemon still runs, stop it yourself (README: Upgrading)"
			fi
		else
			warn "$tg_dest exists but is not executable; replacing it without stopping a daemon"
		fi
	fi

	mv -f "$tg_staged" "$tg_dest" || die "cannot move the new binary to $tg_dest"
	tg_staged=

	# Done.
	say ""
	say "${tg_green}${tg_new_version:-tgmcp} installed to $tg_dest${tg_reset}"

	case ":${PATH:-}:" in
	*:"$tg_dir":* | *:"$tg_dir/":*)
		tg_cmd=tgmcp
		tg_found=$(command -v tgmcp 2>/dev/null || true)
		if [ -n "$tg_found" ] && [ "$tg_found" != "$tg_dest" ]; then
			say ""
			warn "another tgmcp comes first on your PATH: $tg_found"
			tg_cmd=$tg_dest
		fi
		;;
	*)
		say ""
		tg_hint=$tg_dir
		case $tg_dir in
		"${HOME:-/nonexistent}"/*) tg_hint=\$HOME${tg_dir#"${HOME:-}"} ;;
		esac
		say "$tg_dir is not on your PATH. Add it, for example in ~/.profile or ~/.zshrc:"
		say "    export PATH=\"$tg_hint:\$PATH\""
		say "and open a new terminal. Until then run $tg_dest."
		tg_cmd=$tg_dest
		;;
	esac

	say ""
	say "Next step: run ${tg_bold}$tg_cmd${tg_reset} to open the admin UI in your browser and sign in to Telegram."
	say "Setting tgmcp up for an AI agent? Give it $AGENT_URL"
}

setup_colors() {
	tg_bold='' tg_green='' tg_reset=''
	if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then
		tg_bold=$(printf '\033[1m')
		tg_green=$(printf '\033[32m')
		tg_reset=$(printf '\033[0m')
	fi
	tg_ered='' tg_eyellow='' tg_ereset=''
	if [ -t 2 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then
		tg_ered=$(printf '\033[31m')
		tg_eyellow=$(printf '\033[33m')
		tg_ereset=$(printf '\033[0m')
	fi
}

say() {
	printf '%s\n' "$1"
}

warn() {
	printf '%swarning:%s %s\n' "${tg_eyellow:-}" "${tg_ereset:-}" "$1" >&2
}

die() {
	printf '%serror:%s %s\n' "${tg_ered:-}" "${tg_ereset:-}" "$1" >&2
	exit 1
}

cleanup() {
	if [ -n "${tg_staged:-}" ]; then
		rm -f "$tg_staged"
	fi
	if [ -n "${tg_tmp:-}" ]; then
		rm -rf "$tg_tmp"
	fi
}

download() {
	say "Downloading $1"
	if [ "$tg_downloader" = curl ]; then
		curl -fsSL --retry 3 -o "$2" "$1" </dev/null || die "download failed: $1"
	else
		wget -q -O "$2" "$1" </dev/null || die "download failed: $1"
	fi
}

main "$@"
