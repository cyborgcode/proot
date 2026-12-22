v=2.63.23
say "Getting File Browser $v"
fetch "https://github.com/filebrowser/filebrowser/releases/download/v$v/linux-$ARCH-filebrowser.tar.gz" \
	"$(by_arch c55b3450b6ac07ef73b5b49f0b2955a8e755100b71af1df73f9e5d25b12fd27a \
		b14db2bb8033caa3f80205eb6578b2ed0744ebd9e716b790bc4a9703ce909e88)" app.tgz
tar -xzf app.tgz filebrowser
rm app.tgz

if [ ! -f filebrowser.db ]; then
	say "Setting it up"
	# No second password: only phoned can reach its private socket.
	./filebrowser -d filebrowser.db config init --auth.method=noauth --root "$HOME" \
		--branding.name Files --branding.theme dark --branding.disableExternal >/dev/null
	./filebrowser -d filebrowser.db users add phoned "$APP_SECRET" --perm.admin --hideDotfiles >/dev/null
fi
