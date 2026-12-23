// phoned — a home screen for the server in your pocket.
//
//	phoned serve [--listen 127.0.0.1:8689]   start the agent + web UI
//	phoned run --id <id> [--install]         internal: app wrapper (run by tmux)
//	phoned online                            internal: the store app Online
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"runtime"

	"phoned/internal/online"
	"phoned/internal/runner"
	"phoned/internal/server"
	"phoned/internal/tmuxctl"
)

//go:embed web
var webEmbed embed.FS

const (
	version       = "0.8.0"
	defaultListen = "127.0.0.1:8689" // 8689 = t-m-u-x on a phone keypad
	defaultPorts  = "8700-8799"
)

// The server restarts itself by running its program again in the same process.
// Under proot, and so on a phone, only the main thread can do that: if another
// one does, proot loses track of the process and ends it.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		runtime.LockOSThread() // main() stays on the thread that runs init()
	}
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		listen := fs.String("listen", defaultListen,
			"address to listen on (your Tailscale IP, or 0.0.0.0:8689 for the whole network)")
		ports := fs.String("app-ports", defaultPorts, "ports on the same address for the pages of web apps")
		fs.Parse(os.Args[2:])
		if err := serve(*listen, *ports); err != nil {
			fmt.Fprintln(os.Stderr, "phoned:", err)
			os.Exit(1)
		}
	case "run":
		os.Exit(runner.Main(os.Args[2:]))
	case "online":
		os.Exit(online.Main())
	case "version", "--version", "-v":
		fmt.Println("phoned " + version)
	default:
		usage()
		os.Exit(2)
	}
}

func serve(listen, ports string) error {
	var lo, hi int
	if n, _ := fmt.Sscanf(ports, "%d-%d", &lo, &hi); n != 2 || lo < 1 || hi > 65535 || lo > hi {
		return fmt.Errorf("--app-ports must look like %s", defaultPorts)
	}
	if err := tmuxctl.Check(); err != nil {
		return err
	}
	web, err := fs.Sub(webEmbed, "web")
	if err != nil {
		return err
	}
	srv, err := server.New(server.Options{Listen: listen, AppPorts: [2]int{lo, hi}, Version: version, Web: web})
	if err != nil {
		return err
	}
	return srv.ListenAndServe()
}

func usage() {
	fmt.Fprintln(os.Stderr, `phoned — a home screen for the server in your pocket

usage:
  phoned serve [--listen ADDR] [--app-ports LO-HI]
                      start the agent and web UI (default `+defaultListen+`,
                      web apps on ports `+defaultPorts+`)
  phoned version      print version`)
}
