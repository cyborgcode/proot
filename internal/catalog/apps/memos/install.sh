v=0.31.0
say "Getting Memos $v"
fetch "https://github.com/usememos/memos/releases/download/v$v/memos_${v}_linux_$ARCH.tar.gz" \
	"$(by_arch 97489ad1dd669cf63cda411f670ad0c5669148562a27364cb9e54e7ee79e9d4b d99bf9de5e947cd41f7f1ae59e1e97d9af933d1bcc2d1316b3ab1ffe0a69e5c0)" app.tgz
tar -xzf app.tgz memos
rm app.tgz
