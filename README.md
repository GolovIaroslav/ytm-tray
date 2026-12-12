# ytm-tray

**YouTube Music for Linux without keeping a browser open. Background playback in about 80 MB of RAM.**

A browser tab with YouTube Music can take anywhere from half a gigabyte to several gigabytes. ytm-tray uses a browser window only while you pick music. When you close the window, the browser exits completely and the same track keeps playing in [mpv](https://mpv.io), from the same second.

<p align="center"><img src="assets/ytm-tray.png" width="64" alt="ytm-tray icon"></p>

## How much memory it uses

Measured on Arch Linux, KDE Plasma 6 (PSS, the memory a process really owns):

| What is running | RAM |
|---|---|
| Background playback (mpv + tray) | **~75–85 MB** |
| Same, while a track downloads (yt-dlp runs for a few seconds) | +~50 MB for those seconds |
| Browser window open | your browser's usual footprint, only while it is open |

Desktop wrappers for YouTube Music are usually built on Electron, so a full Chromium stays in memory the whole time they run.

## How it works

```
 tray icon ──► "Open browser" ──► Chromium --app window (log in, pick a playlist)
                                         │ you close it
                                         ▼
          yt-dlp downloads the current track + 2 ahead to /tmp
                                         │
                                         ▼
                      mpv plays the local files (audio only)
```

- **Picking music:** a separate Chromium profile in app mode (`--app`). You log in to your Google account there once and the login is kept.
- **Handover:** while the window is open, the tray reads the current track, playlist and position through the Chrome DevTools Protocol. It downloads that track right away, so closing the window switches to mpv in under a second.
- **Background playback:** yt-dlp downloads the current track and 2 tracks ahead into `/tmp` (on most distros that is tmpfs, so nothing is written to your disk). mpv plays the local files, so next/previous is instant. Only the previous, current and 2 upcoming tracks are kept; older ones are deleted immediately.
- **Queue:** the playlist or mix you had open in the browser (up to 100 tracks). A single track continues with its radio, like on the website.
- **Resume:** the track and position are saved every 10 seconds. The next launch continues in the background straight away, without opening the browser.

## Features

- Tray menu: open browser, play/pause, next, previous, like, quit.
- **Like without opening anything:** the "❤ Like" menu item, or **pause and resume 4 times within 10 seconds** (8 presses of play/pause) (works with headphone buttons). A sound confirms success; a different sound means it failed. Liking an already liked track keeps it liked.
- **Dislike and skip:** the "👎 Dislike and skip" menu item, or **Ctrl + Media Next** on KDE Plasma. Media Next alone still just skips.
- Media keys and the desktop media widget work through MPRIS (needs `mpv-mpris`).
- Optional ad muting and skipping inside the browser window ("Skip ads", on by default). Background playback has no ads at all, because only the track itself is downloaded.
- Menu in English or Russian, following the system locale (override with `YTM_LANG=ru` or `YTM_LANG=en`).
- Single instance: launching it again just opens the browser window.

## Hotkeys and commands

On KDE Plasma the tray registers its actions as global shortcuts. Change them in System Settings → Keyboard → Shortcuts → "YouTube Music (ytm-tray)":

| Action | Default |
|---|---|
| Dislike and skip | Ctrl + Media Next |
| Like | not set |
| Open browser | not set |

On other desktops, bind a key to a command in your desktop's settings. The running tray accepts:

```bash
ytm-tray dislike   # also: like, next, prev, toggle, open
```

## Requirements

- Linux with a StatusNotifierItem tray: KDE Plasma, or GNOME with the AppIndicator extension, Xfce, etc.
- [mpv](https://mpv.io)
- [yt-dlp](https://github.com/yt-dlp/yt-dlp) with its YouTube JS challenge solver (`yt-dlp-ejs`), plus a JavaScript runtime: `deno`, `node` or `bun`
- A Chromium-based browser: `chromium`, `google-chrome`, `brave` or `vivaldi` (or set `YTM_BROWSER=/path/to/browser`)
- Optional: `mpv-mpris` for media keys, `pw-play` or `paplay` for the like sounds
- Go 1.22+ to build

ytm-tray is not tied to one distribution: it is a single Go binary (it even builds fully static with `CGO_ENABLED=0`) that calls `mpv`, `yt-dlp` and a browser from your `PATH`. It is tested only on Arch Linux; the commands for other distributions below are a starting point, package names may differ.

Arch Linux:

```bash
sudo pacman -S --needed go mpv mpv-mpris yt-dlp yt-dlp-ejs deno chromium
```

Debian / Ubuntu (the `yt-dlp` package there is usually too old for YouTube, so install it with pipx):

```bash
sudo apt install golang-go mpv mpv-mpris nodejs pipx
pipx install "yt-dlp[default]"
```

Fedora (mpv comes from RPM Fusion):

```bash
sudo dnf install golang mpv nodejs chromium pipx
pipx install "yt-dlp[default]"
```

On Ubuntu, `chromium` is a snap and cannot use a profile inside the hidden `~/.local/share` folder. Install Google Chrome or Brave from their `.deb` packages instead, or point `YTM_BROWSER` at another Chromium-based browser.

## Install

```bash
git clone https://github.com/GolovIaroslav/ytm-tray
cd ytm-tray
go build -ldflags="-s -w" -o ytm-tray .
install -Dm755 ytm-tray ~/.local/bin/ytm-tray
install -Dm644 assets/ytm-tray.png ~/.local/share/icons/hicolor/64x64/apps/ytm-tray.png
install -Dm644 ytm-tray.desktop ~/.local/share/applications/ytm-tray.desktop
```

Then start "YouTube Music (tray)" from the application menu, or run `ytm-tray`.

## Usage

1. On the first start the browser window opens. Log in to YouTube Music and play something.
2. Close the window: playback continues in the background.
3. Left-click the tray icon (or "Open browser") to pick something else. Background playback stops and the window opens on the same track.
4. "Quit" in the tray menu stops everything and saves the position.

## Files

| Path | Contents |
|---|---|
| `~/.local/share/ytm-tray/profile/` | the browser profile (your login) |
| `~/.local/share/ytm-tray/cookies.txt` | YouTube/Google cookies exported from that profile, used by yt-dlp and for likes |
| `~/.local/share/ytm-tray/last.json`, `settings.json` | last track and position, settings |
| `~/.local/share/ytm-tray/log.txt`, `mpv.log` | logs |
| `/tmp/ytm-tray-<uid>/` | up to 4 downloaded tracks, cleared on start and quit |

If a `venv/bin/yt-dlp` exists in `~/.local/share/ytm-tray/`, it is used instead of the system yt-dlp.

## Security and privacy

- Your cookies never leave your machine except in requests to YouTube itself. They are stored with `0600` permissions.
- While the browser window is open, it listens for the Chrome DevTools Protocol on `127.0.0.1:9333`. Any program running as your user could use that port to control this browser profile while the window is open. The port is closed when the window closes.
- Use a separate Google account if you are worried about the account-related risks below.

## Limitations

- After a fresh start the first track takes 5–10 seconds to begin (yt-dlp has to fetch it).
- The background queue is built by YouTube from your account, so a mix may differ slightly from what the browser showed.
- "Previous" goes back one track; older files are already deleted.
- Likes, playlists and search need the browser window.
- Linux only. Tested on Arch Linux with KDE Plasma 6 (Wayland) and PipeWire; other distributions and desktops should work but have not been tried.
- No prebuilt binaries yet: build from source with Go (one command, see Install).

## Disclaimer

ytm-tray is not affiliated with, endorsed by, or connected to Google or YouTube. "YouTube" and "YouTube Music" are trademarks of Google LLC.

ytm-tray uses unofficial interfaces of YouTube Music and downloads audio temporarily for playback, which the YouTube Terms of Service may not allow. Using it is your decision and your responsibility. It is meant for personal listening on your own account; do not use it to redistribute content. The like feature and the browser window act on your own account the same way the website does.

## License

[MIT](LICENSE)
