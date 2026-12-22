# Only the program that runs in the background. phoned itself does what
# Tailscale's command line tool is for, see internal/online.
v=1.106.6
say "Getting Tailscale $v"
fetch "https://pkgs.tailscale.com/stable/tailscale_${v}_$ARCH.tgz" \
	"$(by_arch 76acc25127c51ea02241030e996e986144d8b9e1097140bba84bd37853ed0c28 \
		c5913f5e0ffe507759df6bdc318c6668b808dd798dd48ccdb085403c3b702eb7)" tailscale.tgz
mkdir -p bin
tar -xzf tailscale.tgz -C bin --strip-components=1 "tailscale_${v}_$ARCH/tailscaled"
rm tailscale.tgz
