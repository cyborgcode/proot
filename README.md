<div align="center">

<img src="web/icon-192.png" width="84" alt="">

# phoned

**An old phone makes a fine home server. phoned gives it a home screen.**

Open it in any browser, from anywhere. Tap an icon to run an app,<br>
install new ones from a store, and use a real terminal.

**[Try the demo](https://cyborgcode.github.io/proot/)** ·
[Install it](#install-it) ·
[Make an app for the store](docs/store-apps.md)

<img src="docs/home.webp" width="24%" alt="The home screen: a card with memory and storage, app icons, and a dock with Terminal, Store, Tasks and Settings">
<img src="docs/store.webp" width="24%" alt="The store: a list of apps, each with a Get or Open button">
<img src="docs/files.webp" width="24%" alt="The Files app, open in a window">
<img src="docs/terminal.webp" width="24%" alt="The terminal, with a row of keys that phone keyboards don't have">

</div>

phoned is one small program. It runs on an Android phone, inside [Termux](https://termux.dev) and without root, or on
any Linux computer. You use it from your other devices, or on the phone itself. The demo is the real thing with a
pretend server behind it, so tap whatever you like.

## What you get

- **A home screen.** Icons show what's running and what crashed. Hold one for everything you can do with it, drag them
  where you want them, and switch between open apps like on a phone.
- **A store.** Files, Memos, Navidrome for music, Syncthing, VS Code, Jupyter, Node-RED, Claude Code and more install
  with one tap. Missing something? [Make an app for the store](docs/store-apps.md): it takes two small text files.
- **Your own programs.** Any bot, script or server gets an icon. It can start again after a crash, or run on a
  schedule.
- **A real terminal.** With tabs, scrollback, copy and paste, and the keys that phone keyboards don't have.
- **Web apps in their place.** The pages of your apps open inside phoned, behind the same sign-in, on every device.
- **It looks after things.** When an app crashes you see its last words, and can get a message on your phone through
  [ntfy](https://ntfy.sh). When Android closes everything, one tap starts it all again.
- **It's fast.** On top of your connection, a key press takes a millisecond or two. Nothing is sent while nothing
  happens, and phoned itself needs less than 20 MB of memory. [The numbers](DESIGN.md#how-fast-it-is)

<img src="docs/desktop.webp" alt="On a computer: Node-RED in a window, with the open apps in a bar at the bottom">

## Install it

### On an Android phone

1. Install [Termux from F-Droid](https://f-droid.org/packages/com.termux/), open it, and set up Debian in it:

   ```sh
   pkg install -y proot-distro
   proot-distro install debian
   proot-distro login debian
   ```

2. Now you're in Debian. Install phoned there and start it:

   ```sh
   apt update && apt install -y curl ca-certificates
   curl -fsSL https://cyborgcode.github.io/proot/install.sh | sh
   phoned serve --listen 0.0.0.0:8689
   ```

3. It shows a link and a QR code. Open that on any device in your network, then choose **Add to Home screen** in the
   browser's menu.

Then have a look at [keeping it running](#keep-it-running-on-android), because Android likes to close things.

### On a Linux computer or server

```sh
curl -fsSL https://cyborgcode.github.io/proot/install.sh | sh
phoned serve
```

It needs `tmux`, and tells you if that's missing. Started like this, only the computer itself can open it. See
[from anywhere](#open-it-from-anywhere) for the rest.

### Update

Run the `curl` line again, stop `phoned serve` with Ctrl-C and start it again. Your apps keep running.

If you started it [in the background](#keep-it-running-on-android) on a phone, stop it with `proot-distro kill debian`
instead. That closes your apps too, but one tap brings them back.

## Keep it running on Android

- **Battery:** in Android's settings, set Termux's battery use to *Unrestricted*.
- **Wake lock:** run `termux-wake-lock` in Termux before you log in to Debian, so that the phone doesn't fall asleep.
- **The limit on background programs:** Android 12 and newer close programs once there are more than 32 of them. Turn
  that off once ([details](https://github.com/agnostic-apollo/Android-Docs/blob/master/en/docs/apps/processes/phantom-cached-and-empty-processes.md)):

  | Android | What to do |
  |---|---|
  | 14 and newer | Developer options → *Disable child process restrictions* |
  | 12L and 13 | From a computer: `adb shell settings put global settings_enable_monitor_phantom_procs false` |
  | 12 | From a computer: `adb shell "/system/bin/device_config set_sync_disabled_for_tests persistent; /system/bin/device_config put activity_manager max_phantom_processes 2147483647"` |

- **Leave its Termux session open.** Closing it ends everything in it. You can also start phoned without a session:

  ```sh
  proot-distro login --detach debian -- phoned serve --listen 0.0.0.0:8689
  ```

  `proot-distro kill debian` stops it, and all your apps with it.
- **When the phone restarts:** install [Termux:Boot](https://f-droid.org/packages/com.termux.boot/), open it once, and
  save this as `~/.termux/boot/phoned` in Termux. Your home screen then offers to start your apps again.

  ```sh
  #!/data/data/com.termux/files/usr/bin/sh
  termux-wake-lock
  proot-distro login --detach debian -- phoned serve --listen 0.0.0.0:8689
  ```

## Open it from anywhere

The easiest and safest way is [Tailscale](https://tailscale.com). Install it on the phone and on your other devices, and
they reach each other as if they were all at home. Use the same link, with the phone's Tailscale address in it.

An SSH tunnel works too: `ssh -L 8689:127.0.0.1:8689 -L 8700:127.0.0.1:8700 you@server`. Each web app has a port of its
own, from 8700 up.

> [!WARNING]
> Whoever has the link controls the machine: it includes a terminal. Never open phoned's ports to the internet.

## Good to know

- **The token** in the link is your password. It's in `~/.phoned/token`. To get a new one, delete that file and start
  phoned again.
- **Everything travels as plain http.** Tailscale and SSH encrypt it. Your own Wi-Fi doesn't.
- **Behind https,** for example with a reverse proxy, web apps can't open inside phoned: browsers don't allow that.
- **Debian's clock** starts out on UTC. To see your own time in logs and in the terminal:
  `apt install -y tzdata && ln -sf /usr/share/zoneinfo/Europe/Paris /etc/localtime`. Schedules always use the time where
  you wrote them.
- **It's all tmux underneath.** If phoned ever stops, your apps carry on, and `tmux attach` shows them.
- **Not there yet:** starting your apps by itself after a restart, and one home screen for several servers.

## How it works

```
browser      home screen, app windows, terminals
   │         WebSockets, and one port for each web app
phoned       one Go program with the web page built in
   │
tmux         one window for each app
   │
phoned run   notes how the app ended, keeps its last words, starts it again
   │
your app
```

Each app has its own watcher, `phoned run`, next to it in tmux. So nothing depends on the web page or on `phoned serve`:
stop them, and crashed apps still start again. [DESIGN.md](DESIGN.md) explains the rest.

Everything is in `~/.phoned`, and a copy of that folder is a backup:

| File | What's in it |
|---|---|
| `apps.json` | Your apps. You can edit it by hand. |
| `config.json` | Settings |
| `token` | The token |
| `apps/` | Apps installed from the store |
| `store/` | [Store apps you made yourself](docs/store-apps.md) |
| `runtime/` | Node.js, if an app needs it |
| `state/` | What's running, and the last words of what crashed |

What you make with an app isn't in there. It's in your home folder, for example in `~/Memos`.

## Work on phoned

```sh
git clone https://github.com/cyborgcode/proot phoned && cd phoned
make build     # needs Go 1.25 or newer
make test      # needs tmux
make demo      # the demo site, in dist/demo
```

The web page in `web/` is plain JavaScript, without a build step. New apps for the store are the most welcome
contribution: [here's how](docs/store-apps.md#share-it).

The repository is still called `proot`, an earlier name of phoned. If you used it back then, move your apps over with
`mv ~/.proot ~/.phoned`.

## License

[MIT](LICENSE)
