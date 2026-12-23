#!/bin/sh
# Installs phoned, or updates it:
#
#   curl -fsSL https://cyborgcode.github.io/proot/install.sh | sh
#
# Gets a ready-made binary: from the latest release if there is one,
# otherwise the newest build that passed its tests, from the project's site.
# Settings, all optional: PHONED_BIN_DIR (where to install), PHONED_REPO
# (a fork, as owner/name) and PHONED_SITE (where else to look for binaries).
set -eu

say() { printf '\033[1;36m[phoned]\033[0m %s\n' "$*"; }
die() { printf '\033[1;31m[phoned]\033[0m %s\n' "$*" >&2; exit 1; }

# have COMMAND: inside proot-distro PATH ends with Termux's own programs,
# which don't count, because they aren't made for this system.
have() {
	case "$(command -v "$1")" in
	"" | */com.termux/*) return 1 ;;
	esac
}

# Everything happens in main, which is called on the last line, so a
# download that stops halfway does nothing.
main() {
	repo=${PHONED_REPO:-cyborgcode/proot}
	site=${PHONED_SITE:-https://${repo%%/*}.github.io/${repo#*/}}
	command -v curl >/dev/null 2>&1 || die "Please install curl first."

	case "${PREFIX:-}" in
	*com.termux*) [ -e /etc/os-release ] || in_termux ;;
	esac

	case "$(uname -m)" in
	aarch64 | arm64) name=phoned-linux-arm64 ;;
	x86_64 | amd64) name=phoned-linux-amd64 ;;
	armv7* | armv8l) name=phoned-linux-armv7 ;;
	*) name= ;;
	esac

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	get "https://github.com/$repo/releases/latest/download" || get "$site/bin" || build
	need_tmux

	# An update goes where the old one is; otherwise a folder in PATH.
	old=$(command -v phoned || true)
	if [ -n "${PHONED_BIN_DIR:-}" ]; then
		dir=$PHONED_BIN_DIR
	elif [ -n "$old" ] && [ -w "$(dirname "$old")" ]; then
		dir=$(dirname "$old")
	elif [ -x "$HOME/.local/bin/phoned" ] || [ ! -w /usr/local/bin ]; then
		dir=$HOME/.local/bin
	else
		dir=/usr/local/bin
	fi
	mkdir -p "$dir"
	was=$("$dir/phoned" version 2>/dev/null || true)
	install -m 0755 "$tmp/phoned" "$dir/.phoned.new"
	mv -f "$dir/.phoned.new" "$dir/phoned" # in one step, even while it runs

	say "$("$dir/phoned" version) is installed in $dir"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) say "Add it to your PATH:  export PATH=\"$dir:\$PATH\"" ;;
	esac
	if [ -n "$was" ]; then
		say "If it's running, restart it: in Settings, or with Ctrl-C and the line below. Your apps keep running."
	fi
	say "Start it:  phoned serve"
	say "To open it from other devices too:  phoned serve --listen 0.0.0.0:8689"
}

in_termux() {
	cat <<TEXT
This is Termux itself. phoned runs inside a Linux system there, next to your
apps. Set one up with these commands, one at a time:

    pkg install -y proot-distro
    proot-distro install debian
    proot-distro login debian

and then, inside it:

    apt update && apt install -y curl ca-certificates
    curl -fsSL $site/install.sh | sh
TEXT
	exit 0
}

# get FOLDER_URL: the binary, checked against the checksum next to it.
get() {
	[ -n "$name" ] || return 1
	curl -fsSL --connect-timeout 20 --retry 2 -o "$tmp/sums" "$1/checksums.txt" 2>/dev/null || return 1
	say "Downloading $name"
	curl -fL --connect-timeout 20 --retry 2 --progress-bar -o "$tmp/$name" "$1/$name" || return 1
	(cd "$tmp" && grep " $name\$" sums | sha256sum -c - >/dev/null 2>&1) ||
		die "The download is damaged. Please run this again."
	mv "$tmp/$name" "$tmp/phoned"
}

# The last resort, for unusual processors and forks without binaries.
build() {
	if ! have go; then
		[ -z "$name" ] || die "phoned couldn't be downloaded. Check your connection and run this again."
		die "There's no ready-made phoned for this processor ($(uname -m)). Install Go from https://go.dev/dl and run this again to build it."
	fi
	say "Building from source"
	mkdir "$tmp/src"
	curl -fsSL --connect-timeout 20 "https://github.com/$repo/archive/HEAD.tar.gz" | tar -xzf - -C "$tmp/src" --strip-components=1
	(cd "$tmp/src" && go build -ldflags "-s -w" -o "$tmp/phoned" .) </dev/null || die "Building it failed."
}

need_tmux() {
	! have tmux || return 0
	if [ "$(id -u)" != 0 ] || ! command -v apt-get >/dev/null 2>&1; then
		say "phoned needs tmux, which isn't installed yet. For example:  sudo apt install tmux"
		return
	fi
	say "Installing tmux"
	export DEBIAN_FRONTEND=noninteractive
	{ apt-get install -y --no-install-recommends tmux ||
		{ apt-get update && apt-get install -y --no-install-recommends tmux; }; } </dev/null >"$tmp/log" 2>&1 ||
		{ tail -n 5 "$tmp/log" >&2; die "tmux couldn't be installed. Try:  apt update && apt install tmux"; }
}

main "$@"
