command -v curl >/dev/null 2>&1 || need_pkg curl ca-certificates
need_node 20
npm_app beeper-cli@0.6.9
PATH="$APP_DIR/node_modules/.bin:$PATH"

say "Getting Beeper Server"
beeper install server

say "Sign in to Beeper"
printf 'Your Beeper email: '
read -r email
[ -n "$email" ] || die "No email given."
beeper setup --server --email "$email"
