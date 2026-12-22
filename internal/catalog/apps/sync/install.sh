v=2.2.0
say "Getting Syncthing $v"
fetch "https://github.com/syncthing/syncthing/releases/download/v$v/syncthing-linux-$ARCH-v$v.tar.gz" \
	"$(by_arch b318c3e4952685cc339587a5039a704e5f6c74fe39dd734b5623306f83ae4a36 \
		7482a95771c7ac7adf1b59dd1c471ca11ab54387c35557a209d09a7b363dcda4)" app.tgz
tar -xzf app.tgz --strip-components=1 "syncthing-linux-$ARCH-v$v/syncthing"
rm app.tgz
