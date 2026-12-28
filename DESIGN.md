# How phoned works

This is for people who want to change phoned, or want to know what they're trusting. The [README](README.md) is about
using it, and [this guide](docs/store-apps.md) is about making apps for the store.

## What it's for

One person's own server, which is an old Android phone or any Linux computer, used from a browser on any device. It
should feel like a phone: you tap an icon and the app opens.

It isn't meant for several users, it isn't a container platform, and it doesn't replace tmux. There is no account and no
cloud service. Besides the one program, the server only needs tmux.

A few rules decided most of what follows:

1. **Apps don't depend on phoned.** Stopping, updating or crashing `phoned serve` never touches them.
2. **Don't guess.** What the screen says about an app was written down when it happened, not worked out afterwards.
3. **Don't start processes to find things out.** That is slow under proot, where every system call takes a detour.
   Reading a file is fast.
4. **Do nothing while nobody is looking.** It's a phone, with a battery.
5. **It has to work without root, systemd and Docker,** because Debian on a phone has none of them.

## The parts

```
browser ──── HTTP, WebSocket ──── phoned serve ──── apps.json, config.json
   │                                │     │
   │                                │     └─ state/<id>.json   (reads)
   └──── one port per web app ──────┘                 ▲
                                                      │ (writes)
                       tmux window ─── phoned run ────┘
                                          │
                                       your app
```

| Where | What it does |
|---|---|
| `main.go` | `phoned serve`, `phoned version`, and two that only tmux calls: `phoned run` and `phoned online` |
| `internal/server` | The API, live updates (`hub.go`), terminals (`term.go`) and the page's own files (`assets.go`) |
| `internal/supervisor` | What the buttons do: start, stop, install, remove |
| `internal/runner` | `phoned run`, the watcher around each app |
| `internal/state` | The files in `~/.phoned`, and what an app's status is |
| `internal/procstat` | Processes: is it still the same one, what belongs to it, what does it use |
| `internal/tmuxctl`, `internal/view` | tmux commands, and showing a tmux window in a browser |
| `internal/gateway` | The pages of web apps |
| `internal/catalog` | The store: its apps and their install scripts |
| `internal/online` | [Online](#online), the store app that makes phoned reachable from anywhere |
| `internal/update` | [Updating](#updating) phoned itself |
| `internal/sched`, `internal/notify` | Schedules, and messages through ntfy |
| `web/` | The page: `core.js` (connection, menus), `shell.js` (windows), `home.js`, `apps.js`, `terminal.js` |

## Apps

### The watcher

Each app has a tmux window. In it runs `phoned run --id <id>`, which starts the app, waits for it, and writes down how it
ended. When an app fails, the window stays open with the error on the screen.

Two programs work on the same folder without getting in each other's way, because each file has one writer. Only
`phoned serve` writes `apps.json`, and only the watcher writes `state/<id>.json`.

To ask a watcher for something, `phoned serve` first leaves a flag (`state/<id>.stopped` or `<id>.restart`) and then
sends it a signal. The watcher looks for flags once more before every wait, so a request can't fall in between. When
buttons are pressed on two devices at once, the last one wins.

### What belongs to an app

A command is usually a shell that starts something else, which may start more. So an app is a **process group and all of
its descendants**, even those that moved to a group of their own. Stop sends all of them a SIGTERM, and after 5 seconds
a SIGKILL. CPU and memory are added up over all of them too.

A process is remembered by its number *and* its start time. Numbers get used again, especially after a restart, and
phoned must never stop a stranger.

### Status

| Status | How phoned knows |
|---|---|
| running | The process on record exists and has the right start time |
| exited, crashed | The watcher recorded an exit code or a signal |
| crashloop | It crashed 5 times in 2 minutes, so the watcher gave up |
| stopped | Somebody pressed Stop or Ctrl-C |
| killed | The record says running, but the app and its watcher are both gone, or its window was closed. Usually that was Android, or a restart |
| installing, install-failed, not-installed | The same for the store's install script |
| created | Never started |

"Killed" is the one that matters most on a phone. It's what the *Start again* card on the home screen collects.

### Starting again

`autorestart` is `off`, `on-crash` or `always`. The watcher waits 1 second, then 2, 4 and so on, up to a minute. An app
that ran for a minute starts over at 1 second. After 5 crashes in 2 minutes it stops trying.

The watcher does all this by itself, so it also works while `phoned serve` is down. The last 200 lines of a crashed app
are kept in `state/<id>.crash`.

Apps marked with `boot` also start when `phoned serve` does, if no app is running at that moment. That's how it looks after
the machine restarted. If one is running, only phoned was restarted, and it leaves everything alone.

### Schedules

A schedule is a cron expression with the time zone of the browser it was written in. Debian on a phone is always on UTC,
so "every day at 3:00" would otherwise mean something else. phoned carries its own list of time zones, because a fresh
Debian has none.

## Terminals

For every open terminal, `phoned serve` starts `tmux attach` in a real pseudo-terminal, on a temporary session that shows
just one window. A key goes from the browser through an open WebSocket straight into it, and whatever tmux draws comes back
the same way. No process is started per key press.

- Closing a terminal in the browser doesn't touch the program in it.
- When two devices look at the same window, it takes the size of the one that was used last.
- A new window starts out as wide as the screen that connected last. If it got narrower later, long lines would wrap, and
  tmux would move the first ones out of sight.
- Older output, up to 3000 lines, is only fetched when someone scrolls up.
- If a program uses the mouse, swiping turns its wheel. Otherwise it scrolls through the older output.

## Web apps

Web apps listen on a Unix socket or on 127.0.0.1, and phoned passes their pages on. Each one gets **a port of its own**,
from 8700 up:

- Most web apps break when they're moved to a path like `/apps/notes/`.
- To a browser, another port is another website. So an app's page can't read phoned's token or control phoned.

To open one, the page asks the API for a ticket, which works once and for one minute. The app's port trades it for a
cookie that is valid for that app only. phoned removes its own cookies before passing a request on.

Apps are told that they're visited locally (`Host: localhost`, and `Origin` and `Referer` to match), since many refuse
anything else.

Simple servers send a file's date without saying how long it may be kept. Browsers then show the old version for a while
after somebody edited it, so phoned makes them ask each time.

On a phone every app can connect to 127.0.0.1. That's why the store's apps use a Unix socket in a private folder, or a
random password that phoned enters by itself.

## The store

An app in the store is a folder in [`internal/catalog/apps`](internal/catalog/apps) with an `app.json` and an
`install.sh`. They're built into the program, so what you install is what was tested with that version. Folders in
`~/.phoned/store` are read each time the store opens and come on top.

- Install scripts run in the app's window, under the same watcher. You can follow them, answer their questions, and see
  why one failed.
- They start with [`prelude.sh`](internal/catalog/prelude.sh), which has the shared commands. Every download has a fixed
  version and a checksum.
- Files go to `apps/<id>`, which is deleted with the app. Shared Node.js versions go to `runtime/`. What people make
  stays in their home folder.
- An update takes over the store's new command and description, except for what you changed yourself. To tell the two
  apart, phoned keeps the definition it last installed in `apps/<id>/.store.json`.

### Online

The app that makes phoned reachable from anywhere is in the store, but it's a part of phoned: it runs `phoned online`,
which starts Tailscale's own program and tells it what to do. That program keeps its network to itself, so it needs
neither root nor Android's VPN, and it changes nothing about the machine.

There are two ways in, on different ports:

- **Home** is phoned and its web apps, under the same port numbers as at home but with https. Only devices in the owner's
  Tailscale network get there, and they need the token all the same.
- **The door** is port 443, the only one that can be open to the internet, because that's where Claude comes from. It is
  open only after the owner has tapped Connect Claude or Let Claude call me, and allowed it at Tailscale. Each of these
  has one address, `/mcp` or `/calls`, and wants a key that's good for nothing else.

Behind `/mcp` is Beeper's MCP server. Beeper's own token is good for the whole account, so it stays on the machine. The
door takes every message apart and puts it together again: what Beeper reads is what was checked. Until the owner allows
more, only tools with a name like `search_chats` or `get_chat` get through, and all others are answered with an
explanation.

Behind `/calls` is [Ringback](#ringback), on the socket that only the owner's programs can open. All of its tools get
through, since all they can do is call the owner.

Tailscale ties both ways to a connection that `phoned online` holds. When that ends, however it ends, they're gone. The
names of machines with https are in public lists, so this one is called `phoned` for everybody.

### Ringback

This store app lets Claude call its owner. [Ringback](https://github.com/mohitbadwal/ringback) has the engine for that: it
rings, plays, records, and notices interruptions. The app keeps that part as it is and replaces what's around it, since a
phone is slower than the computers it was made for:

- **Speech.** Ringback starts a program for every sentence and compiles another one for listening. Here both are models
  in one ready-made package, sherpa-onnx, loaded while the phone rings and dropped five minutes after the call. They need
  about 1.1 GB in between. The model that listens gets confused by silence, so a small one finds the speech first.
- **Listening.** NVIDIA's Parakeet understands them. In a test with many accents, noise and quiet voices it got 3 to 5 % of
  the words wrong; the smaller Moonshine got 8 to 15 %, and is only used on servers with less than 5 GB of memory. Ringback
  decides by loudness who is speaking, begins to listen when its own line is over, and stops after 15 seconds. The app
  replaces that part: it records without a gap, so early words and what's said while Claude thinks count too, tells speech
  from noise with a model, and waits longer after a word like "and".
- **Sound.** By itself PJSIP would talk over Speex, which is outdated, leave out quiet parts and cut everything above
  8 kHz. The app puts Opus first and works at 48 kHz, because the crispness of a voice is up there. How many steps the
  voice model takes for a sentence depends on how fast the server turned out to be.
- **Voice.** There is one, the first of Supertonic 3. With fewer than six steps it hisses: at four, the sounds above 4 kHz
  are 11 dB louder. So a slow server never goes below six. Abbreviations, units and addresses are written out before they
  are spoken; "22°C" was "22 doksi" without that.
- **Pauses.** Claude's answer is turned into sound sentence by sentence, a long first one in two parts, and the first plays
  while the others are being made. Their words are being worked out while the app still waits whether they go on. How long
  it waits depends on the last word and on the melody, which a small model judges (Smart Turn): 0.6 seconds if both
  say that they are done, up to 2.6 after an "and". It works without that model too, only slower.
- **Gemini** can talk in Claude's place, if the owner chose that and gave a key. Sound then streams between PJSIP and
  Google's Live API ([`gemini.py`](internal/catalog/apps/ringback/gemini.py)), and none of the models here are loaded. It
  connects before the phone rings. If that fails, Claude talks itself. Claude's `about` goes into Gemini's instructions,
  and `get_conversation` waits for the end of the call, in steps of 45 seconds since longer requests would be cut off.
  Gemini has one tool, to hang up. Google ends connections after some minutes, so the app connects again where the
  conversation was. Old parts of long calls are dropped at 12,000 tokens, because every answer may count all of them
  again, and the free plan allows 65,000 a minute. If Google rejects these finer settings, it goes on without them.
  The voices to choose from come from Google's list, which is asked for once a day. It has no recordings, so Gemini says
  a sentence with every voice that's tapped, and the last 100 of these are kept.
- **Weak Wi-Fi.** The sound is marked as a call, takes 32 kbit/s, and carries spare data for small gaps. The models run at
  a lower priority than the sending.
- **PJSIP** makes the calls, and has to be compiled. Leaving out sound cards, video and rare codecs makes that a matter
  of minutes. The file that connects it to Python isn't optimized, because that takes most of the time and gains nothing.
- **Linphone's certificate is checked.** Ringback skips that, and then anyone in between could listen in.
- **Limits.** Ten calls an hour, and it hangs up when Claude hasn't said anything for two minutes.

The Linphone password and Gemini's key are in the app's folder, readable only by the owner, because calls need them.

## Updating

Whoever updates phoned may be far away from it, so a new version that doesn't start would lock them out. That's why the
download has to match its checksum, and has to run and say its version, before it takes the old one's place. The swap is
a single rename.

Then phoned doesn't stop and start: its process runs the new program from the beginning (`exec`). It keeps its process
number, its terminal and its options. Whatever started it, be it a shell, Termux:Boot or systemd, sees nothing happen,
and nothing outside phoned is needed to bring it back. The apps belong to tmux and don't notice either. Only Online is
restarted as well after an update, because it's a part of phoned.

Under proot this works only from the main thread. From any other, proot loses track of the process, so `main.go` keeps
the main thread for it.

phoned looks for a newer version when somebody opens its settings, and never by itself.

## Live updates

Each open page has one WebSocket. A single watcher serves all of them: every 250 ms it looks at the timestamps of two
folders, and it reads files only if those changed. Every 2 seconds it checks for processes that disappeared without a
trace. It sends only what's different, and it sleeps when nobody is connected.

Things that change all the time, like CPU and memory, are only measured while someone has a screen open that shows them.

A connection can look fine long after the network under it is gone, which happens a lot on phones. So the page checks it
every 15 seconds and each time you come back to it. If there's no answer within 6 seconds, it connects again.

## The page

Plain JavaScript and CSS, without a framework and without a build step, built into the program.

- **Fast to open.** It shows what it knew last time and corrects that when the server answers. Files are cached for good
  under a name with their checksum, so a second visit is one small request.
- **Windows stay alive.** Switching away from an app hides its window. The six most recently used stay open.
- **Every window has an address,** so Back, reloading and bookmarks work.
- **It's an app.** On https, a [service worker](web/sw.js) stores the page and the files it names, so an installed phoned
  opens without waiting for the server. It never touches `/api`. Browsers don't allow this on plain http, where phoned
  works as before.
- **The top on iPhones.** Since iOS 26, a page that runs under the clock (`black-translucent`) gets a dark blur there, and
  nothing in the page turns it off. So phoned starts below the clock, and iOS continues the color of what's fixed at the
  top: `--edge`, into which every wallpaper fades. It only looks for that color again when something appears there, so
  a strip does for a moment. iOS reads the setting when the icon is added; older icons have to be added again.
- **It keeps up.** The server tells every page which page it has now. If that's another one, the new files are fetched
  first and then the page reloads, but not while a form or a web app is open: then the home screen offers it. If the old
  page comes back all the same, the stored files are thrown away. After an app was edited, its open window
  shows what it opens now.
- **The phone's keyboard** covers a page instead of shrinking it. Everything is inside one box that follows the visible
  part of the screen, so the terminal's extra keys sit right above the keyboard.

The [demo](https://cyborgcode.github.io/proot/) is this same page with [`demo-mock.js`](web/demo-mock.js), a pretend
server that runs in the browser.

## How fast it is

Measured on a PC, first directly and then with Termux's own proot around everything. A phone's processor is slower, but
the work is the same.

| | Directly | With proot |
|---|---|---|
| Key press until it shows up | 1.2 ms | 1.3 ms |
| Terminal appears | 20 ms | 56 ms |
| Start an app | 14 ms | 17 ms |
| Restart an app | 1.9 ms | 3.0 ms |
| A crash is on the home screen after | 219 ms | 185 ms |
| Messages while nothing happens | none | none |
| Memory used by `phoned serve` | 17 MB | 17 MB |

On a slow mobile connection the first visit takes about a second and 134 KB. The next one takes 0.2 seconds and 1 KB.

## Security

phoned includes a terminal, so whoever gets in controls the machine.

- It listens on 127.0.0.1 unless told otherwise.
- Everything except the empty page needs the token, WebSockets included. It's random, and it isn't a cookie, so other
  websites can't use it behind your back. In the link it comes after the `#`, a part that browsers don't send anywhere,
  and the page removes it from the address bar.
- The token, the list of apps, their sockets and what's installed can only be read by you.
- phoned speaks plain http and leaves encryption to Tailscale, WireGuard or SSH. It shouldn't be on the open internet,
  with or without https. The two addresses that [Online](#online) can open there don't lead to phoned.
- Apps run as you and aren't isolated from each other. The store's downloads are checked, but an app can do whatever you
  can.

## Android

Things that surprised us, all of them with [proot-distro](https://github.com/termux/proot-distro) 5:

- Closing the login session ends everything in it, tmux included. `login --detach` avoids that.
- Android 12 and newer end programs without a message once there are more than 32 in the background. See the
  [README](README.md#keep-it-running-on-android).
- Termux's own programs are at the end of `PATH` in Debian. That's handy for apps, which can call `termux-battery-status`
  and the like. But Termux's tmux or Node.js don't count as installed: phoned, its installer and the store's install
  scripts ignore them.
- The host name is always `localhost`, there's no time zone, and the Debian image is so small that even `curl` and the
  certificates are missing.
- `/proc/stat`, `/proc/uptime` and `/proc/loadavg` contain made-up numbers, because Android hides the real ones. phoned
  uses none of them.
- Under proot, a process mustn't start another one while it's being closed, or it hangs. The watcher only writes files at
  that point.
- tmux can go on without a single window. It normally quits with its last one, but it waits for its clients first, and one
  that hangs keeps it there. Then it answers everything with `no current target`, except a request for a new session, so
  that's what phoned makes.

## Tests

`make test` runs real apps in a tmux server of its own: starting, crashing, stopping, installing from a pretend store,
terminals and web pages. It was run with tmux 3.1c, 3.3a, 3.4, 3.5a and 3.6a.

For Online, a small imitation plays Tailscale's program. The real one was tried against its makers' own test server, on a
PC and under Termux's proot. Ringback was tried with a second PJSIP as the phone, which answers with a recorded voice,
declines, hangs up, or shows a wrong certificate.

Every store app's `app.json` and script is checked too. Installing them for real takes a network and a few minutes, so do
that by hand before a new version of an app goes in.

## Publishing

A push that changes more than the documentation runs the tests and then publishes the [site](https://cyborgcode.github.io/proot/) with GitHub Pages: the demo, the
installer and the programs it downloads. Pushing a tag like `v0.5.0` also attaches them to a release, which the installer
then prefers.

## Not done

- One home screen for several servers.
- Changing the token without restarting phoned.
- Several people with different rights. That would be another product.

## The name

A Unix daemon has a `d` at the end, like `sshd`. This one is your phone's. It was called `muxboard` at first and then
`proot`, which was too easy to confuse with the program Termux uses. The repository still has that name.
