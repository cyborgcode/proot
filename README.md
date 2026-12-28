<div align="center">

<img src="docs/logo.svg" width="84" alt="">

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
- **From anywhere.** The app Online connects your other devices, wherever they are. It can also let Claude look things up
  in your chats, or call you on the phone. [How that works](#open-it-from-anywhere)
- **It looks after things.** When an app crashes you see its last words, and can get a message on your phone through
  [ntfy](https://ntfy.sh). When Android closes everything, one tap starts it all again.
- **It updates itself.** A tap in Settings gets the newest version, from wherever you are.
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

3. It shows a link and a QR code. Open that on any device in your network.

Then have a look at [keeping it running](#keep-it-running-on-android), because Android likes to close things.

### On a Linux computer or server

```sh
curl -fsSL https://cyborgcode.github.io/proot/install.sh | sh
phoned serve
```

It needs `tmux`, and tells you if that's missing. Started like this, only the computer itself can open it. See
[from anywhere](#open-it-from-anywhere) for the rest.

### Update

Open **Settings → Software** on any of your devices and tap **Update**. phoned gets the new version, checks that it runs
on your server, and restarts itself. That takes a few seconds, and your apps keep running. **Restart** is there too, for
when something seems stuck.

Before version 0.8 there was no such button. Run the `curl` line once more, stop `phoned serve` with Ctrl-C and start it
again. If it runs [in the background](#keep-it-running-on-android) on a phone, stop it with `proot-distro kill debian`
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

### Start on boot

1. In phoned, open **Settings → Start on boot** and switch on the apps that should start by themselves.
2. For phoned itself, install [Termux:Boot](https://f-droid.org/packages/com.termux.boot/) from the same place as
   Termux, and open it once.
3. Paste this in Termux, not in Debian:

   ```sh
   mkdir -p ~/.termux/boot && cat >~/.termux/boot/phoned <<'END'
   #!/data/data/com.termux/files/usr/bin/sh
   termux-wake-lock
   proot-distro login --detach debian -- phoned serve --listen 0.0.0.0:8689
   END
   chmod +x ~/.termux/boot/phoned
   ```

After a restart, unlock the phone once: Android starts nothing before that. For the apps you didn't choose, your home
screen offers to start those that were running.

### See the battery

Android doesn't let phoned read the battery by itself. To see it on the home screen, install
[Termux:API](https://f-droid.org/packages/com.termux.api/) from the same place as Termux, then run this in Termux, not in
Debian:

```sh
pkg install -y termux-api
```

It appears within a few minutes.

## Open it from anywhere

Get **Online** from phoned's store and open it. It takes you through the rest:

1. Sign in to [Tailscale](https://tailscale.com), a private network between your own devices. It's free for personal
   use. Then allow the secure address, with one more tap.
2. Install Tailscale's app on your other phone or computer, and sign in there with the same account.
3. Open the link there, or scan its code. That's your home screen, with the terminal and all your apps.

<div align="center">
<img src="docs/online.webp" width="32%" alt="The app Online: install Tailscale on the other device, then open a link or scan its code">
<img src="docs/claude.webp" width="32%" alt="The app Online: the address and the key for Claude, with the steps for adding them, and a switch that lets Claude send messages">
</div>

That address also makes phoned a real app: open **Settings → Install**. It gets its own icon, opens at once even when the
server is away, and updates itself whenever your server does. iPhones ask for your sign-in link once more; the steps
there show how. On a plain `http://` address browsers only add a shortcut.

Only your own devices get in, and everything travels encrypted. On an Android phone Online leaves the VPN alone, so
that stays free for something else.

After the phone restarts, nobody gets in from outside until Online runs again, you included. So switch it on under
[Start on boot](#start-on-boot).

If you'd rather do without it, an SSH tunnel works too: `ssh -L 8689:127.0.0.1:8689 -L 8700:127.0.0.1:8700 you@server`.
Each web app has a port of its own, from 8700 up.

> [!WARNING]
> Whoever has the link controls the machine: it includes a terminal. Never open phoned's ports to the internet. Online
> doesn't do that either.

### Let Claude into your chats

With **Beeper** from the store, your chats from WhatsApp, Signal, Telegram and others are in one place on your server.
In Online, tap **Connect Claude**: you get an address and a key to paste into Claude's
[connectors](https://claude.ai/customize/connectors). After that it works wherever you use Claude, Claude Duet
included.

- The address is open to the internet, because that's where Claude comes from. It leads only to Beeper, and only with
  the key. phoned, its terminal and your other apps stay closed.
- Claude can search and read all your chats. Sending is off until you turn it on.
- **Disconnect Claude** closes the address right away.

### Let Claude call you

With **Ringback** from the store, Claude can ring your phone and talk with you. The calls go through the free app
[Linphone](https://www.linphone.org) over the internet, so they cost nothing.

1. Install Linphone on the phone that should ring, and make a free account there.
2. Get Ringback from phoned's store. It compiles a part of itself, so give it a few minutes. Then open it, enter the
   same account, and tap **Call me now**.
3. In Online, tap **Let Claude call me**, and add the address and the key it shows to Claude's
   [connectors](https://claude.ai/customize/connectors).

Then tell Claude: "Call me and tell me a joke."

- The calls have an address and a key of their own, which lead only to Ringback. Whoever has that key can ring you, up
  to ten times an hour, and nothing else.
- What you say is turned into text on your server, and Claude gets the text. It works in English only.
- It's more like a walkie-talkie than a person: there's a pause before each answer.
- For a faster talk, choose **Gemini** on Ringback's page. Claude still starts the call and tells Gemini what it's about,
  and reads what was said afterwards. You can hear and choose from Google's more than 2,000 voices there. You need an API key from [Google AI Studio](https://aistudio.google.com/apikey).
  Your voice then goes to Google; with a free key, Google may use it to improve its products, and people may listen to it.
- After a call, Ringback's page shows where its pauses came from, and how much sound got lost on the way. If the voice
  stutters, look at the Wi-Fi of both phones, and at the [wake lock](#keep-it-running-on-android) on the server.
- If it mishears you, hold the phone to your ear or use a headset. On loudspeaker it may hear Claude's own voice too.
- Focus and silent mode can keep the phone from ringing. For what really matters, have Claude write to you as well.

The calls are made by [Ringback](https://github.com/mohitbadwal/ringback) and [PJSIP](https://www.pjsip.org), and
[sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx) speaks and listens.
[Smart Turn](https://github.com/pipecat-ai/smart-turn) notices when you're done.

## Good to know

- **The token** in the link is your password. It's in `~/.phoned/token`. To get a new one, delete that file and start
  phoned again.
- **At home everything travels as plain http,** so others in the same Wi-Fi could read along. Through Online or SSH it's
  encrypted.
- **With a reverse proxy of your own,** pass on the ports from 8700 up as well, under the same numbers, and with https if
  phoned has it. That's where web apps open.
- **Debian's clock** starts out on UTC. To see your own time in logs and in the terminal:
  `apt install -y tzdata && ln -sf /usr/share/zoneinfo/Europe/Paris /etc/localtime`. Schedules always use the time where
  you wrote them.
- **It's all tmux underneath.** If phoned ever stops, your apps carry on, and `tmux attach` shows them.
- **Not there yet:** one home screen for several servers.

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
