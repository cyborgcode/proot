v=0.65.0
say "Getting Navidrome $v"
fetch "https://github.com/navidrome/navidrome/releases/download/v$v/navidrome_${v}_linux_$ARCH.tar.gz" \
	"$(by_arch 3f2a9348b882eff50c8317cbcf297793700e8a98a1a0d8b31473453c3db19dbb \
		27a0509daa301c42a8e2b72acbec5152ac549b53f34f882eb48354c68ee7a3e8)" app.tgz
tar -xzf app.tgz navidrome
rm app.tgz
