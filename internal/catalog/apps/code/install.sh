v=4.151.0
say "Getting VS Code (code-server $v)"
fetch "https://github.com/coder/code-server/releases/download/v$v/code-server-$v-linux-$ARCH.tar.gz" \
	"$(by_arch c63a93feaf4f902ca3af7a0ce784777d0a0abbcfcf29376a722406696b75b4ef \
		91df6a8166151ff511b353a9e6b55eb07ac510c72f22d1ec2b6283e97a3bdd1a)" app.tgz
say "Unpacking"
rm -rf code-server.new && mkdir code-server.new
tar -xzf app.tgz -C code-server.new --strip-components=1
rm app.tgz
rm -rf code-server && mv code-server.new code-server
