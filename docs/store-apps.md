# Make an app for the store

A store app is a folder with two small text files, and any others it needs:

- **`app.json`** says what the app is called, how to start it, and where its page is.
- **`install.sh`** gets everything it needs, the way you'd do it by hand.

phoned takes care of the rest: the icon, the Get button, progress, starting and stopping, crash logs,
updates, and opening the app's page from your other devices behind the same sign-in.

Your app works on your own phone right away. If others could use it too, [share it](#share-it) and it
becomes part of the store.

> [!TIP]
> Only want an icon for a script you already have? That's quicker: open the Store, tap
> **Add your own app** and enter its command.

**On this page:** [Your first one](#your-first-one) · [A real one](#a-real-one) ·
[app.json](#appjson) · [install.sh](#installsh) · [Variables](#variables) ·
[How an app should behave](#how-an-app-should-behave) · [When something goes wrong](#when-something-goes-wrong) ·
[Share it](#share-it) · [Update it](#update-it)

## Your first one

Open the **Terminal** on your home screen and paste this:

```sh
mkdir -p ~/.phoned/store/hello && cd ~/.phoned/store/hello

cat >app.json <<'END'
{
  "name": "Hello",
  "version": "1",
  "tagline": "My first store app",
  "icon": "👋",
  "color": "#7a4fd0",
  "kind": "web",
  "web": "8123",
  "cmd": "exec python3 -m http.server $PORT --bind 127.0.0.1 --directory \"$APP_DIR/page\""
}
END

cat >install.sh <<'END'
need_python
mkdir -p page
echo '<h1>Hello from my phone</h1>' >page/index.html
END
```

Now open the **Store**. Hello is near the bottom, under *Your own*. Tap **Get**, then **Open**.

**To change it,** edit the files, then hold its icon and tap **Reinstall**. If there's a mistake in
`app.json`, the Store tells you what it is and on which line.

The folder's name is the app's id. It can have small letters, digits and dashes. Give it the id of an app that's
already in the store, and yours takes its place, which is handy for trying out changes to that one.

## A real one

This is Memos, the notes app, as it is in the store. It downloads one program, checks that it's the right one, and
runs it on a private socket.

`app.json`

```json
{
  "name": "Memos", "version": "0.31.0", "category": "Everyday", "order": 20,
  "tagline": "Quick notes that live on your server",
  "about": "Write notes like short posts: Markdown, tags, checklists, photos and search. Made to work well on a phone.",
  "notes": ["The first time, it asks you to create an account. It stays on your server."],
  "size": "65 MB", "homepage": "https://usememos.com",
  "keeps": "Your notes stay in ~/Memos.",
  "icon": "note", "color": "#1f9d76", "kind": "web", "autorestart": "on-crash",
  "cmd": "mkdir -p \"$HOME/Memos\"; exec \"$APP_DIR/memos\" --unix-sock \"$APP_SOCK\" --data \"$HOME/Memos\"",
  "web": "unix:$APP_SOCK"
}
```

`install.sh`

```sh
v=0.31.0
say "Getting Memos $v"
fetch "https://github.com/usememos/memos/releases/download/v$v/memos_${v}_linux_$ARCH.tar.gz" \
	"$(by_arch 97489ad1dd669cf63cda411f670ad0c5669148562a27364cb9e54e7ee79e9d4b d99bf9de5e947cd41f7f1ae59e1e97d9af933d1bcc2d1316b3ab1ffe0a69e5c0)" app.tgz
tar -xzf app.tgz memos
rm app.tgz
```

The easiest way to make your own is to copy one that works in a similar way:

| Your app is | Start from |
|---|---|
| a program to download | [`memos`](../internal/catalog/apps/memos), [`sync`](../internal/catalog/apps/sync) |
| a Node.js package | [`nodered`](../internal/catalog/apps/nodered), [`claude`](../internal/catalog/apps/claude) |
| a Python package | [`jupyter`](../internal/catalog/apps/jupyter) |
| a program that you wrote yourself | [`ringback`](../internal/catalog/apps/ringback) |
| a Debian package | [`commander`](../internal/catalog/apps/commander), [`htop`](../internal/catalog/apps/htop) |
| something that asks questions while installing | [`beeper`](../internal/catalog/apps/beeper) |

## app.json

Only `name` and `cmd` are required to try an app. To [share it](#share-it), fill in everything in the first two tables.

**How it runs**

| Field | What it is |
|---|---|
| `cmd` | The command that starts it. It runs with `sh`, in your home folder. |
| `kind` | What tapping the icon does. `web` opens its page, `terminal` opens the program itself, and `service` shows the output of something that works in the background. Without it, an app that has `web` is a `web` app and any other is a `service`. |
| `web` | For `web` apps: [where its page is](#where-its-page-is). |
| `version` | Any text, in quotes. When it changes, people who have the app get an **Update** button. |

**How it looks in the store**

| Field | What it is |
|---|---|
| `name` | The name under the icon. Up to 12 letters or so fit. |
| `icon` | One of `chat` `code` `columns` `flow` `folder` `gauge` `globe` `music` `note` `notebook` `spark` `sync` `terminal`. An emoji works for your own apps. New icons go in [`core.js`](../web/js/core.js). |
| `color` | The color behind the icon, like `#1f9d76`. |
| `tagline` | One line: what it's for. |
| `about` | Two or three sentences: what you can do with it. |
| `size` | How much storage it takes once it's installed, like `65 MB`. |
| `homepage` | The project's website, starting with `https://`. |
| `category` | `Everyday`, `Build`, `Terminal` or `Connect`. |
| `order` | Its place in the store. Files is 10 and Beeper is 110. |

**Only if you need them**

| Field | What it is |
|---|---|
| `autorestart` | What happens when it ends: `off` (the default), `on-crash` or `always`. |
| `path` | The page to open, if it isn't `/`. |
| `notes` | A list of things to know before installing. |
| `keeps` | What stays when someone removes the app, like `Your notes stay in ~/Memos.` |
| `interactive` | `true` if `install.sh` asks questions, so that people get to see them. |
| `experimental` | What hasn't been tested yet, in a sentence. |

### Where its page is

| `web` | When to use it |
|---|---|
| `"unix:$APP_SOCK"` | The program can listen on a Unix socket. **The best choice,** because only phoned can connect to it. |
| `"http://phoned:$APP_SECRET@localhost:8123"` | It listens on a port, and can ask for a name and password. phoned signs in by itself. |
| `"8123"` | It listens on a port and can't ask for a password. |

> [!IMPORTANT]
> On a phone, every Android app can connect to a port on 127.0.0.1. phoned's sign-in protects your app from other
> devices, but not from other apps on the same phone. That's why a socket or a password is better.

If it has to be a port, choose an unusual one that nothing else uses. 8689 and 8700 to 8799 belong to phoned. Make the
program listen on `127.0.0.1` only.

## install.sh

It runs as you, in a terminal, in the app's own folder (`$APP_DIR`), which is empty the first time. A few things to know:

- It's a plain `sh` script, and **stops at the first command that fails**.
- It runs **again** for every update and reinstall, so it has to cope with what's already there: `mkdir -p`, not
  `mkdir`.
- Put everything in `$APP_DIR`. That's what gets deleted when someone removes the app.
- If there's nothing to install, leave the file out. Apps that you share need one.
- Other files that you put next to `install.sh` are copied to `$APP_DIR` before it runs, each time. That's the place for
  a small program or page of your own. Folders and hidden files aren't copied.

These commands are ready to use in it:

| Command | What it does |
|---|---|
| `say TEXT` | Shows what's going on. |
| `die TEXT` | Stops with an error message. |
| `fetch ADDRESS SHA256 FILE` | Downloads a file and makes sure it's exactly the one you tested. |
| `by_arch ARM64 AMD64` | Gives the first value on phones, the second on PCs. Use it for checksums. |
| `need_pkg NAME...` | Installs Debian packages that are missing. |
| `need_node MAJOR` | Provides Node.js, at least that version, for the script and for the app. |
| `npm_app PACKAGE@VERSION` | Installs an npm package in the app's folder. Its commands are in `$APP_DIR/node_modules/.bin`. |
| `need_python` | Provides Python 3 with `venv`. |
| `as_root COMMAND...` | Runs something as root, with `sudo` if needed. |

`$ARCH` is `arm64` on phones and `amd64` on PCs. To get a checksum, download the file and compare it with what the
project publishes:

```sh
curl -fsSL https://example.com/program-arm64.tar.gz | sha256sum
```

## Variables

Both `cmd` and `install.sh` can use these:

| Variable | What it is |
|---|---|
| `$APP_DIR` | The app's own folder. Everything in it is deleted when the app is removed. |
| `$HOME` | Your home folder, for what people make with the app. |
| `$APP_SOCK` | Where to create a private socket for its page. |
| `$APP_SECRET` | A random password, different for every installed app. |
| `$PORT` | The port, if `web` is just a number. |
| `$APP_ID` | The app's id. |
| `$PHONED` | phoned's own program. [`online`](../internal/catalog/apps/online) uses it, because it's a part of phoned. |

## How an app should behave

- **Stay in the foreground.** The app counts as running for as long as `cmd` does. Start the program with `exec`, and
  leave out `&` and options like `--daemon`.
- **Stop when asked.** Stop and Restart send it a SIGTERM, which most programs understand. After 5 seconds it's
  forced to end.
- **Keep people's work safe.** Notes, projects and recordings belong in the home folder, in a folder named after the
  app, like `~/Memos`. Say so in `keeps`.
- **Don't ask for a second password** if you can avoid it. phoned has already checked who's there. If the app insists on
  an account, mention it in `notes`.
- **Get by without root, systemd and Docker.** None of them work in Debian on a phone.

## When something goes wrong

| What you see | What to do |
|---|---|
| Red text under your app in the Store | That's the mistake in `app.json`. Fix it and open the Store again. |
| It couldn't be installed | Tap the icon to see the output. Fix `install.sh`, then tap **Retry** in the Store. |
| It crashes when you open it | Hold the icon and tap **What happened?** |
| "Still starting" | Nothing answered where `web` says the page is. Hold the icon and tap **Show output**: programs often print the address they use. |
| The page stays empty | Some pages don't work inside a window. Tap the name at the bottom, then **Open in new tab**. |
| Your changes don't show | Hold the icon and tap **Reinstall**. |

What's installed is in `~/.phoned/apps/<id>`.

## Share it

### With everyone, in the store

First try it the way others will use it:

- [ ] Get it, use it, stop it, and open it again.
- [ ] Reinstall it while it's running. Is everything you made still there?
- [ ] Remove it and get it again. Is it still there?
- [ ] Try it on a phone. Most people will use it there.

Then send it as a pull request:

1. [Fork this repository](https://github.com/cyborgcode/proot/fork) and get your copy:
   ```sh
   git clone https://github.com/YOUR-NAME/proot && cd proot
   ```
2. Put your app next to the others, and fill in all the fields from the first two tables:
   ```sh
   cp -r ~/.phoned/store/hello internal/catalog/apps/
   ```
3. If you have Go, check it. If not, GitHub does that when you open the pull request.
   ```sh
   go test ./internal/catalog
   ```
4. Commit and push it, then open the pull request. Mention what you tested it on.

Once it's merged, it reaches everyone with their next update of phoned.

Apps in the store are free to use and come from their project's own downloads. Every download has a fixed version and a
checksum for both phones (`arm64`) and PCs (`amd64`).

### With a few people, or just your own devices

`~/.phoned/store` is an ordinary folder, so it can be a Git repository with several apps in it:

```
my-apps/
├── README.md
├── hello/
│   ├── app.json
│   └── install.sh
└── weather/
    ├── app.json
    └── install.sh
```

Put it on GitHub, and this adds all of them to someone's store (`apt install git` if it's missing):

```sh
git clone https://github.com/YOUR-NAME/my-apps ~/.phoned/store
```

`git -C ~/.phoned/store pull` gets the latest versions. If there already is a `store` folder, clone it somewhere else and
copy the app folders into yours.

> [!WARNING]
> Install scripts can do anything you can do. Only add apps from people you trust.

## Update it

Change `version`, and whatever else is new: the address, the checksums, the command. Everyone who has the app gets it
together with their next update of phoned, or with the **Update** button in the Store. Their files stay, and so does anything they changed about the app themselves, like its name or color.
