# Runs before every store app's install.sh. The script starts in $APP_DIR,
# which is the app's alone; it should be safe to run again, because that is
# how updates and retries work.
set -eu
cd "$APP_DIR"

# Inside proot-distro PATH ends with Android's and Termux's own programs, which
# aren't made for this system: Termux's Node.js says that it runs on Android.
case ":$PATH:" in
*:/usr/bin:*/com.termux/*)
	PATH=$(echo "$PATH" | tr : '\n' | grep -v -e /com.termux/ -e '^/system/' | paste -sd: -)
	;;
esac

say() { printf '\n\033[1;36m%s\033[0m\n' "$*"; }
die() { printf '\n\033[1;31m%s\033[0m\n' "$*" >&2; exit 1; }

case "$(uname -m)" in
	aarch64 | arm64) ARCH=arm64 ;;
	x86_64 | amd64) ARCH=amd64 ;;
	*) die "This app isn't available for $(uname -m) processors." ;;
esac

# by_arch ARM64_VALUE AMD64_VALUE
by_arch() { if [ "$ARCH" = arm64 ]; then echo "$1"; else echo "$2"; fi; }

as_root() {
	if [ "$(id -u)" = 0 ]; then
		"$@"
	elif command -v sudo >/dev/null 2>&1; then
		sudo "$@"
	else
		die "This needs root: $*"
	fi
}

# need_pkg PACKAGE...: Debian packages, installed only if missing.
need_pkg() {
	missing=
	for p in "$@"; do
		dpkg -s "$p" >/dev/null 2>&1 || missing="$missing $p"
	done
	[ -n "$missing" ] || return 0
	command -v apt-get >/dev/null 2>&1 || die "Please install these first:$missing"
	say "Installing$missing"
	# shellcheck disable=SC2086
	apt_install $missing || { as_root apt-get update && apt_install $missing; }
}
apt_install() {
	as_root env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 \
		install -y --no-install-recommends "$@"
}

# fetch URL SHA256 FILE: a download that must be exactly what we expect.
fetch() {
	command -v curl >/dev/null 2>&1 || need_pkg curl ca-certificates
	curl -fL --retry 3 --connect-timeout 20 --progress-bar -o "$3.part" "$1"
	echo "$2  $3.part" | sha256sum -c - >/dev/null 2>&1 || {
		rm -f "$3.part"
		die "The download doesn't match its checksum, so it was thrown away."
	}
	mv "$3.part" "$3"
}

# need_node MAJOR: Node.js of at least that version, for this script and
# for the app. Debian's is often too old, so phoned keeps one of its own.
need_node() {
	v=24.24.0
	have=$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)
	if [ "$have" -ge "$1" ] && command -v npm >/dev/null 2>&1; then
		return 0
	fi
	home="$PHONED_RUNTIME/node-v$v"
	# Apps being installed at the same time take turns, and share it.
	mkdir -p "$PHONED_RUNTIME"
	exec 9>"$PHONED_RUNTIME/.lock"
	if command -v flock >/dev/null 2>&1 && ! flock -n 9; then
		say "Waiting for another install to finish"
		flock 9
	fi
	if [ ! -x "$home/bin/node" ]; then
		say "Getting Node.js $v"
		fetch "https://nodejs.org/dist/v$v/node-v$v-linux-$(by_arch arm64 x64).tar.gz" \
			"$(by_arch b6f6681e3560e4d61ffbcd6686e25640624276f4b6b28015647bbeee0fb9a5a8 \
				dde10a3a9dc4b3a942ecd0aef322dd9ed3ad869eebe7988cfba8101efd6ea937)" node.tgz
		rm -rf "$home.part" && mkdir -p "$home.part"
		tar -xzf node.tgz -C "$home.part" --strip-components=1
		rm node.tgz
		mv "$home.part" "$home"
	fi
	exec 9>&-
	PATH="$home/bin:$PATH"
	export PATH
	echo "PATH='$home/bin':\"\$PATH\"; export PATH" >>"$APP_DIR/.env.sh"
}

# npm_app PACKAGE@VERSION: into this app's folder, nothing global.
npm_app() {
	say "Installing $1"
	npm install --prefix "$APP_DIR" --no-fund --no-audit --loglevel=error "$1"
}

# need_python: python3 with virtual environments.
need_python() {
	python3 -c 'import venv, ensurepip' >/dev/null 2>&1 || need_pkg python3 python3-venv
}
