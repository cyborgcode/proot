need_node 20
npm_app beeper-cli@0.6.9
PATH="$APP_DIR/node_modules/.bin:$PATH"
dir="${BEEPER_CLI_CONFIG_DIR:-$HOME/.beeper}"
server="$dir/bin/beeper-server"

# Beeper's tool shows what went wrong as a bug of its own, with a page of
# details. Only the message itself helps here.
try() {
	"$@" 2>error.txt && return
	sed -n -e '/unexpected error/{n;s/^│ *//p;q;}' -e '/^[^┌]/{p;q;}' error.txt >&2
	return 1
}

# The first start downloads the tool itself, and can't move it to another disk,
# which is what /tmp is on many PCs.
say "Getting Beeper's command line tool"
mkdir -p "$HOME/.cache"
TMPDIR="$HOME/.cache" beeper --version
[ -f "$dir/targets/server.json" ] || beeper targets add server

cat >start.sh <<'START'
# Runs Beeper Server with the settings that Beeper's tool keeps for it. The tool
# itself would put it in the background, where phoned can't see or stop it.
# Written by phoned's store; reinstalling replaces it.
dir="${BEEPER_CLI_CONFIG_DIR:-$HOME/.beeper}"
if [ ! -f "$dir/targets/server.json" ]; then
	echo "Beeper isn't set up. Reinstall it from the store."
	exit 1
fi
setting() { node -p 'require(process.argv[1])[process.argv[2]]' "$dir/targets/server.json" "$1"; }
port=$(setting port) && data=$(setting dataDir) || exit 1

# Two servers would write to the same files, so one that's still there has to
# end first, however it was started.
running() {
	# shellcheck disable=SC2062
	printf '%s\n' "--data-dir=$data" "BEEPER_SERVER_DATA_DIR=$data" |
		grep -lszxF -f - /proc/[0-9]*/cmdline /proc/[0-9]*/environ | cut -d/ -f3 | sort -u
}
for signal in TERM KILL; do
	for i in $(seq 50); do
		pids=$(running)
		[ -n "$pids" ] || break 2
		# shellcheck disable=SC2086
		[ "$i" -gt 1 ] || kill -s "$signal" $pids 2>/dev/null
		sleep .2
	done
done
rm -f "$dir/run/profiles/server.json" # where the tool notes that it started one
[ "$1" != stop ] || exit 0

echo "Beeper Server: http://127.0.0.1:$port"
echo "For AI tools on this machine: http://127.0.0.1:$port/v0/mcp"
export BEEPER_SERVER_DATA_DIR="$data"
exec "$dir/bin/beeper-server" --host=127.0.0.1 --port="$port" --data-dir="$data" --server-env=production </dev/null
START
sh start.sh stop

if [ -x "$server" ]; then
	say "Looking for a newer Beeper Server"
	old=$(readlink -f "$server")
	try beeper update --server >/dev/null || echo "So the one that's here stays."
	new=$(readlink -f "$server")
	# The tool leaves the one that it replaced behind.
	case "$old" in
	"$new") ;;
	"$dir"/apps/server/*/beeper-server) rm -rf "${old%/*}" ;;
	esac
else
	/sbin/ldconfig -p 2>/dev/null | grep -q 'libsecret-1\.so\.0' || need_pkg libsecret-1-0
	say "Getting Beeper Server"
	try beeper install server >/dev/null ||
		die "That didn't work. Beeper's tool gives up after 2 minutes, so a slow connection can be why."
fi

say "Starting Beeper Server"
echo "The first time, this can take a few minutes."
sh start.sh >server.txt 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || :' EXIT
trap 'exit 1' HUP INT TERM

# What has to happen next: the state in Beeper's words, or ask, wait or answer
# while another device has to confirm this one.
next() {
	beeper status -t server --json 2>/dev/null | node -e '
		const { state, message, app } = JSON.parse(require("fs").readFileSync(0)).data.readiness;
		const v = app?.verification;
		console.log(/ 40[13] /.test(message) ? "needs-login"
			: !/verification/.test(state) ? state
			: !v || /cancelled|error/.test(v.state) ? "ask"
			: v.availableActions.some((a) => a !== "cancel") ? "answer" : "wait");' 2>/dev/null
}
tell() {
	[ -n "$told" ] || say "Open Beeper on another device and accept this new one"
	told=1
}
# with_key PROBLEM: the recovery key does what another device can't.
with_key() {
	say "$1"
	echo "Press Enter to try again. If you have no other device with Beeper, type your recovery key instead."
	read -r key || exit 1
	[ -n "$key" ] && { try beeper verify recovery-key -t server --key "$key" >/dev/null || :; }
}

email='' told='' last='' rounds=0
while :; do
	kill -0 "$pid" 2>/dev/null || {
		cat server.txt
		die "Beeper Server ended by itself."
	}
	now=$(next) || now=
	[ "$now" = "$last" ] || rounds=0
	last=$now
	rounds=$((rounds + 1))
	case "$now" in
	ready | needs-first-sync) break ;;
	needs-login)
		say "Sign in to Beeper"
		echo "Beeper sends you a code, and then asks for your OK on a device where you already use it."
		printf 'Your Beeper email%s: ' "${email:+ [$email]}"
		read -r line || exit 1
		email=${line:-$email}
		[ -z "$email" ] || try beeper setup -t server --email "$email" || :
		;;
	ask)
		if [ -z "$told" ] || ! with_key "Beeper didn't get your OK"; then
			told=''
			tell
			try beeper verify start -t server >/dev/null || sleep 2
		fi
		;;
	answer) try beeper verify -t server || try beeper verify cancel -t server >/dev/null || : ;;
	needs-secrets | needs-recovery-key)
		# Usually the other device sends them after a moment.
		if [ "$rounds" -lt 20 ]; then
			sleep 2
		elif ! with_key "Beeper still needs the keys to your chats"; then
			rounds=0
		fi
		;;
	*)
		[ "$now" != wait ] || tell
		if [ "$rounds" -ge 200 ]; then
			say "Beeper isn't ready yet (${now:-no answer})"
			echo "Reinstalling it goes on from here. Press Enter to finish for now."
			read -r line || :
			break
		fi
		sleep 2
		;;
	esac
done
sh start.sh stop
rm -f server.txt error.txt
