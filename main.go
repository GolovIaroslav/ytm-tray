// ytm-tray: YouTube Music in the system tray with a small memory footprint.
// A Chromium --app window is used only to pick music; when it is closed,
// playback continues in mpv (audio only) from the same track and position.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
	"github.com/gorilla/websocket"
)

const cdpPort = 9333

var (
	dataDir    string
	profileDir string
	cookieFile string
	mpvSock    string
	appSock    string
	cacheDir   string
)

// What was playing last (from the browser or from mpv).
type track struct {
	ID      string  `json:"id"`
	List    string  `json:"list"`
	T       float64 `json:"t"`
	Playing bool    `json:"playing"`
	Title   string  `json:"title"`
}

type app struct {
	mu      sync.Mutex
	browser *exec.Cmd
	mpv     *exec.Cmd
	sess    *session
	last    track
	seekTo  *track // apply this position once the browser player is ready

	mTitle, mOpen, mPause, mNext, mPrev, mLike, mDislike, mAds, mQuit *systray.MenuItem
}

var A = &app{}

func main() {
	home, _ := os.UserHomeDir()
	dataDir = filepath.Join(home, ".local/share/ytm-tray")
	profileDir = filepath.Join(dataDir, "profile")
	cookieFile = filepath.Join(dataDir, "cookies.txt")
	mpvSock = filepath.Join(dataDir, "mpv.sock")
	appSock = filepath.Join(dataDir, "app.sock")
	// /tmp is tmpfs (RAM): no SSD writes; only ~4 small files live there
	cacheDir = filepath.Join(os.TempDir(), fmt.Sprintf("ytm-tray-%d", os.Getuid()))
	os.MkdirAll(profileDir, 0o700)

	lf, err := os.OpenFile(filepath.Join(dataDir, "log.txt"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		log.SetOutput(lf)
	}

	// Single instance. "ytm-tray <command>" sends the command to the running
	// tray (for global hotkeys); a plain second launch opens the browser.
	cmdName := "open"
	if len(os.Args) > 1 {
		cmdName = os.Args[1]
		if _, ok := commands[cmdName]; !ok {
			fmt.Fprintf(os.Stderr, "usage: ytm-tray [%s]\n", strings.Join(commandNames(), "|"))
			os.Exit(2)
		}
	}
	if c, err := net.Dial("unix", appSock); err == nil {
		c.Write([]byte(cmdName + "\n"))
		c.Close()
		return
	}
	if cmdName != "open" {
		fmt.Fprintln(os.Stderr, "ytm-tray is not running")
		os.Exit(1)
	}
	os.Remove(appSock)
	if l, err := net.Listen("unix", appSock); err == nil {
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				line, _ := bufio.NewReader(c).ReadString('\n')
				c.Close()
				if f, ok := commands[strings.TrimSpace(line)]; ok {
					go f()
				}
			}
		}()
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; systray.Quit() }()

	A.last = loadLast()
	clearCache()
	systray.Run(onReady, onExit)
}

func onReady() {
	systray.SetIcon(makeIcon())
	systray.SetTitle("YouTube Music")
	systray.SetTooltip("YouTube Music")
	systray.SetOnTapped(func() { go A.openBrowser() })
	go registerHotkeys()

	A.mTitle = systray.AddMenuItem(tr("Nothing playing", "Ничего не играет"), "")
	A.mTitle.Disable()
	systray.AddSeparator()
	A.mOpen = systray.AddMenuItem(tr("Open browser", "Открыть браузер"), "YouTube Music")
	A.mPause = systray.AddMenuItem(tr("Play / pause", "Пауза / играть"), "")
	A.mNext = systray.AddMenuItem(tr("Next", "Следующий"), "")
	A.mPrev = systray.AddMenuItem(tr("Previous", "Предыдущий"), "")
	A.mLike = systray.AddMenuItem(tr("❤ Like", "❤ Лайк"), tr("Like the current track (or pause and resume 4 times in 10 s)", "Лайк текущему треку (или 4 раза пауза-плей за 10 с)"))
	A.mDislike = systray.AddMenuItem(tr("👎 Dislike and skip", "👎 Дизлайк и дальше"), tr("Dislike the current track and play the next one", "Дизлайк текущему треку и следующий трек"))
	systray.AddSeparator()
	A.mAds = systray.AddMenuItemCheckbox(tr("Skip ads", "Автопропуск рекламы"), tr("Mute and skip ads in the browser window", "Глушить и проматывать рекламу в окне"), loadSettings().AdSkip)
	A.mQuit = systray.AddMenuItem(tr("Quit", "Выход"), "")

	go func() {
		for {
			select {
			case <-A.mOpen.ClickedCh:
				go A.openBrowser()
			case <-A.mPause.ClickedCh:
				commands["toggle"]()
			case <-A.mNext.ClickedCh:
				commands["next"]()
			case <-A.mPrev.ClickedCh:
				commands["prev"]()
			case <-A.mLike.ClickedCh:
				go A.likeCurrent()
			case <-A.mDislike.ClickedCh:
				go A.dislikeCurrent()
			case <-A.mAds.ClickedCh:
				if A.mAds.Checked() {
					A.mAds.Uncheck()
				} else {
					A.mAds.Check()
				}
				saveSettings(settings{AdSkip: A.mAds.Checked()})
			case <-A.mQuit.ClickedCh:
				systray.Quit()
				return
			}
		}
	}()

	// Remember the position while mpv plays (survives app restarts).
	go func() {
		for range time.Tick(10 * time.Second) {
			if st, ok := A.mpvState(); ok {
				A.mu.Lock()
				A.last = st
				A.mu.Unlock()
				saveLast(st)
			}
		}
	}()

	// Start: continue the last track in the background; the browser only
	// opens on request (or on the very first run, to log in and pick music).
	if A.last.ID != "" {
		t := A.last
		t.Playing = true
		go A.startMpv(t)
	} else {
		go A.openBrowser()
	}
}

func onExit() {
	if st, ok := A.mpvState(); ok {
		A.mu.Lock()
		A.last = st
		A.mu.Unlock()
	}
	A.mu.Lock()
	saveLast(A.last)
	A.mu.Unlock()
	A.stopMpv()
	os.RemoveAll(cacheDir)
	A.mu.Lock()
	if A.browser != nil && A.browser.Process != nil {
		A.browser.Process.Signal(syscall.SIGTERM)
	}
	A.mu.Unlock()
	os.Remove(appSock)
}

// ---------- browser side ----------

func (a *app) openBrowser() {
	a.mu.Lock()
	if a.browser != nil {
		a.mu.Unlock()
		cdpEval(`window.focus()`) // already open; best effort
		cdpCmd("Page.bringToFront", nil)
		return
	}
	a.mu.Unlock()

	// Take over from mpv: remember where it was, then stop it.
	target := "https://music.youtube.com/"
	if st, ok := a.mpvState(); ok && st.ID != "" {
		a.mu.Lock()
		a.last = st
		a.mu.Unlock()
	}
	a.stopMpv()
	a.mu.Lock()
	if a.last.ID != "" {
		target = watchURL(a.last)
		t := a.last
		a.seekTo = &t
	}
	a.mu.Unlock()

	cmd := exec.Command(browserPath(),
		"--user-data-dir="+profileDir,
		"--app="+target,
		fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
		"--remote-allow-origins=http://127.0.0.1",
		"--password-store=basic",
		"--no-first-run", "--no-default-browser-check",
		"--autoplay-policy=no-user-gesture-required",
		"--class=ytm-tray",
	)
	if err := cmd.Start(); err != nil {
		log.Println("chromium:", err)
		return
	}
	a.mu.Lock()
	a.browser = cmd
	a.mu.Unlock()
	log.Println("browser started", target)

	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	a.watchBrowser(done)

	a.mu.Lock()
	a.browser = nil
	st := a.last
	a.mu.Unlock()
	log.Printf("browser closed, last=%+v", st)
	if st.ID != "" && st.Playing {
		a.startMpv(st)
	} else {
		a.setTitle(tr("Nothing playing", "Ничего не играет"))
	}
}

const stateJS = `(()=>{try{
 const p=document.querySelector('#movie_player'); const v=document.querySelector('video');
 const u=new URL(location.href);
 let id=u.searchParams.get('v')||'', list=u.searchParams.get('list')||'';
 let t=v?v.currentTime:0, playing=v?!v.paused:false, ready=false;
 if(p&&p.getVideoData){const d=p.getVideoData(); if(d&&d.video_id){id=d.video_id; ready=true;}
   const pl=p.getPlaylistId&&p.getPlaylistId(); if(pl) list=pl;
   t=p.getCurrentTime(); playing=p.getPlayerState()==1;}
 const title=[document.querySelector('ytmusic-player-bar .title')?.textContent,
   document.querySelector('ytmusic-player-bar .byline')?.textContent?.split('•')[0]].filter(Boolean).join(' — ').trim();
 return JSON.stringify({id,list,t,playing,title,ready});
}catch(e){return JSON.stringify({err:String(e)})}})()`

func (a *app) watchBrowser(done chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	n := 0
	noPage := 0
	prefetched := ""
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		n++
		if _, err := findPage(); err != nil {
			// window closed but chromium lingering in background?
			if n > 10 {
				noPage++
				if noPage >= 3 {
					a.mu.Lock()
					if a.browser != nil && a.browser.Process != nil {
						a.browser.Process.Signal(syscall.SIGTERM)
					}
					a.mu.Unlock()
				}
			}
			continue
		}
		noPage = 0
		cdpEval(fmt.Sprintf("window.__ytmAdSkip=%v;", a.mAds != nil && a.mAds.Checked()) + adSkipJS)
		raw, err := cdpEval(stateJS)
		if err != nil {
			continue
		}
		var st struct {
			track
			Ready bool `json:"ready"`
		}
		if json.Unmarshal([]byte(raw), &st) != nil {
			continue
		}
		a.mu.Lock()
		if s := a.seekTo; s != nil && st.Ready && st.ID == s.ID {
			a.seekTo = nil
			a.mu.Unlock()
			cdpEval(fmt.Sprintf(`movie_player.seekTo(%f,true);movie_player.playVideo()`, s.T))
			continue
		}
		if st.ID != "" && st.Ready {
			if st.ID != prefetched {
				if prefetched != "" {
					dropID(prefetched) // browser moved on: old prefetch not needed
				}
				prefetched = st.ID
				// prefetch what the browser plays: closing the window then
				// switches to mpv without waiting for a download
				go fetchTrack(context.Background(), st.ID)
			}
			a.last = st.track
			if n%5 == 0 {
				go saveLast(st.track)
			}
		}
		a.mu.Unlock()
		if st.Title != "" {
			a.setTitle(st.Title)
		}
		if n%15 == 1 {
			saveCookies()
		}
	}
}

// Installed once per page load: every 250ms, while an ad shows, mute it,
// jump to its end and press "Skip". Controlled by window.__ytmAdSkip.
const adSkipJS = `(()=>{if(window.__ytmAdInstalled)return;window.__ytmAdInstalled=true;
setInterval(()=>{const p=document.querySelector('#movie_player');const v=p&&p.querySelector('video');if(!p||!v)return;
 const ad=p.classList.contains('ad-showing')||p.classList.contains('ad-interrupting');
 if(ad&&window.__ytmAdSkip){
  if(!v.muted){v.muted=true;window.__ytmAdMuted=true;}
  if(isFinite(v.duration)&&v.duration>0&&v.currentTime<v.duration-0.3)v.currentTime=v.duration-0.1;
  document.querySelectorAll('.ytp-ad-skip-button,.ytp-ad-skip-button-modern,.ytp-skip-ad-button,.ytp-ad-skip-button-container button').forEach(b=>b.click());
 }else if(!ad&&window.__ytmAdMuted){v.muted=false;window.__ytmAdMuted=false;}
},250);})();`

type settings struct {
	AdSkip bool `json:"adskip"`
}

func loadSettings() settings {
	st := settings{AdSkip: true}
	if b, err := os.ReadFile(filepath.Join(dataDir, "settings.json")); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func saveSettings(st settings) {
	b, _ := json.Marshal(st)
	os.WriteFile(filepath.Join(dataDir, "settings.json"), b, 0o600)
}

func watchURL(t track) string {
	q := url.Values{}
	q.Set("v", t.ID)
	if t.List != "" {
		q.Set("list", t.List)
	}
	return "https://music.youtube.com/watch?" + q.Encode()
}

// ---------- Chrome DevTools Protocol (tiny client) ----------

func findPage() (string, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", cdpPort))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var ts []struct{ Type, URL, WebSocketDebuggerURL string }
	if err := json.NewDecoder(resp.Body).Decode(&ts); err != nil {
		return "", err
	}
	for _, t := range ts {
		if t.Type == "page" && strings.Contains(t.URL, "music.youtube.com") {
			return t.WebSocketDebuggerURL, nil
		}
	}
	for _, t := range ts {
		if t.Type == "page" && !strings.HasPrefix(t.URL, "devtools://") {
			return t.WebSocketDebuggerURL, nil
		}
	}
	return "", fmt.Errorf("no page")
}

var (
	cdpMu   sync.Mutex
	cdpConn *websocket.Conn
	cdpWS   string
	cdpID   int
)

func cdpCmd(method string, params any) (json.RawMessage, error) {
	ws, err := findPage()
	if err != nil {
		return nil, err
	}
	cdpMu.Lock()
	defer cdpMu.Unlock()
	if cdpConn == nil || cdpWS != ws {
		if cdpConn != nil {
			cdpConn.Close()
		}
		d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
		c, _, err := d.Dial(ws, http.Header{"Origin": {"http://127.0.0.1"}})
		if err != nil {
			cdpConn = nil
			return nil, err
		}
		cdpConn, cdpWS = c, ws
	}
	cdpID++
	id := cdpID
	if params == nil {
		params = map[string]any{}
	}
	cdpConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	cdpConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := cdpConn.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		cdpConn.Close()
		cdpConn = nil
		return nil, err
	}
	for {
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := cdpConn.ReadJSON(&m); err != nil {
			cdpConn.Close()
			cdpConn = nil
			return nil, err
		}
		if m.ID == id {
			if len(m.Error) > 0 {
				return nil, fmt.Errorf("cdp: %s", m.Error)
			}
			return m.Result, nil
		}
	}
}

func cdpEval(js string) (string, error) {
	r, err := cdpCmd("Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true})
	if err != nil {
		return "", err
	}
	var v struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	json.Unmarshal(r, &v)
	s, _ := v.Result.Value.(string)
	return s, nil
}

// Export youtube/google cookies of the app profile to a Netscape cookies.txt for yt-dlp.
func saveCookies() {
	r, err := cdpCmd("Network.getAllCookies", nil)
	if err != nil {
		return
	}
	var v struct {
		Cookies []struct {
			Name, Value, Domain, Path string
			Expires                   float64
			Secure, Session           bool
		} `json:"cookies"`
	}
	if json.Unmarshal(r, &v) != nil || len(v.Cookies) == 0 {
		return
	}
	var b bytes.Buffer
	b.WriteString("# Netscape HTTP Cookie File\n")
	for _, c := range v.Cookies {
		if !strings.Contains(c.Domain, "youtube.com") && !strings.Contains(c.Domain, "google.com") {
			continue
		}
		sub := "FALSE"
		if strings.HasPrefix(c.Domain, ".") {
			sub = "TRUE"
		}
		sec := "FALSE"
		if c.Secure {
			sec = "TRUE"
		}
		exp := int64(0)
		if !c.Session && c.Expires > 0 {
			exp = int64(c.Expires)
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", c.Domain, sub, c.Path, sec, exp, c.Name, c.Value)
	}
	tmp := cookieFile + ".tmp"
	if os.WriteFile(tmp, b.Bytes(), 0o600) == nil {
		os.Rename(tmp, cookieFile)
	}
}

// ---------- mpv side ----------

func mpvScriptArgs() []string {
	for _, p := range []string{filepath.Join(dataDir, "mpris/usr/lib/mpv-mpris/mpris.so"), "/usr/lib/mpv-mpris/mpris.so", "/etc/mpv/scripts/mpris.so", "/usr/share/mpv/scripts/mpris.so"} {
		if _, err := os.Stat(p); err == nil {
			return []string{"--script=" + p}
		}
	}
	return nil
}

func ytdlPath() string {
	if p := filepath.Join(dataDir, "venv/bin/yt-dlp"); fileExists(p) {
		return p
	}
	return "yt-dlp"
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// One mpv run: the queue of track IDs and how far downloads/playback got.
type session struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	ctx    context.Context

	mu      sync.Mutex
	queue   []string // track IDs in play order
	fetched bool     // queue fully fetched
	dl      int      // files handed to mpv
	pos     int      // mpv playlist-pos (-1 = nothing yet)

	resetStart bool     // set "start" back to none after the first file loads
	files      []string // local file per mpv playlist index ("" = deleted)
	skipNext   bool     // "next" pressed before the next file was ready
}

const ahead = 2 // tracks downloaded in advance

// Playback: our own downloader fetches the current track and keeps 2 more
// ready on disk; mpv only plays local files (no 403s, almost no gaps).
func (a *app) startMpv(t track) {
	a.stopMpv()
	os.MkdirAll(cacheDir, 0o700)
	args := []string{
		"--no-config", "--no-video", "--vo=null", "--force-window=no", "--idle=yes",
		"--no-terminal", "--audio-display=no", "--ytdl=no",
		"--input-ipc-server=" + mpvSock,
		"--log-file=" + filepath.Join(dataDir, "mpv.log"),
		"--title=YouTube Music",
		// own name for PipeWire: otherwise WirePlumber restores the volume
		// remembered for any old "mpv" stream (was 44%)
		"--audio-client-name=ytm-tray",
	}
	if !t.Playing {
		args = append(args, "--pause")
	}
	args = append(args, mpvScriptArgs()...)
	cmd := exec.Command("mpv", args...)
	if err := cmd.Start(); err != nil {
		log.Println("mpv:", err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	ss := &session{cmd: cmd, ctx: ctx, cancel: cancel, queue: []string{t.ID}, pos: -1}
	a.mu.Lock()
	a.mpv = cmd
	a.sess = ss
	a.last = t
	a.mu.Unlock()
	log.Printf("mpv started for %s at %.0fs", t.ID, t.T)
	a.setTitle("⏳ " + t.Title)
	go func() {
		cmd.Wait()
		cancel()
		a.mu.Lock()
		if a.mpv == cmd {
			a.mpv = nil
			a.sess = nil
			a.mu.Unlock()
			a.setTitle(tr("Nothing playing", "Ничего не играет"))
		} else {
			a.mu.Unlock()
		}
	}()
	go a.mpvEvents(ss)
	// No playlist (single track): continue with its radio, like the site does.
	q := t
	if q.List == "" {
		q.List = "RDAMVM" + t.ID
	}
	go a.fetchQueue(ss, q)
	go a.downloader(ss, t)
}

// Fetch up to 100 tracks of the list and queue those after the current one.
func (a *app) fetchQueue(ss *session, t track) {
	defer func() { ss.mu.Lock(); ss.fetched = true; ss.mu.Unlock() }()
	args := append([]string{"--no-warnings", "-4",
		"--flat-playlist", "-I", "1:100", "--print", "id"}, jsRuntimeArgs()...)
	if fileExists(cookieFile) {
		args = append(args, "--cookies", cookieFile)
	}
	args = append(args, watchURL(t))
	out, err := exec.CommandContext(ss.ctx, ytdlPath(), args...).Output()
	if err != nil {
		log.Println("queue:", err)
	}
	ids := strings.Fields(string(out))
	start := 0
	for i, id := range ids {
		if id == t.ID {
			start = i + 1
			break
		}
	}
	ss.mu.Lock()
	for _, id := range ids[start:] {
		if id != t.ID {
			ss.queue = append(ss.queue, id)
		}
	}
	n := len(ss.queue) - 1
	ss.mu.Unlock()
	log.Printf("queue: %d tracks after current", n)
}

func (a *app) downloader(ss *session, first track) {
	for i := 0; ; {
		if ss.ctx.Err() != nil {
			return
		}
		ss.mu.Lock()
		qlen, fetched, need := len(ss.queue), ss.fetched, ss.dl-1-ss.pos < ahead
		var id string
		if i < qlen {
			id = ss.queue[i]
		}
		ss.mu.Unlock()
		if i >= qlen {
			if fetched {
				return
			}
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if !need {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		i++
		t0 := time.Now()
		path, title, err := fetchTrack(ss.ctx, id)
		if err != nil {
			log.Printf("download %s: %v", id, err)
			continue
		}
		// mpv may still be starting: wait for its IPC socket
		for k := 0; k < 100 && ss.ctx.Err() == nil; k++ {
			if _, err := mpvSend("get_property", "idle-active"); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		opts := "force-media-title=" + mpvOptStr(title)
		if i == 1 && first.T > 1 {
			// global start for the first file only; reset on file-loaded
			mpvSend("set_property", "start", fmt.Sprintf("%d", int(first.T-1)))
			ss.mu.Lock()
			ss.resetStart = true
			ss.mu.Unlock()
		}
		if _, err := mpvSend("loadfile", path, "append-play", -1, opts); err != nil {
			log.Println("loadfile:", err)
			continue
		}
		ss.mu.Lock()
		ss.dl++
		ss.files = append(ss.files, path)
		skip := ss.skipNext && ss.dl-1 > ss.pos
		if skip {
			ss.skipNext = false
		}
		ss.mu.Unlock()
		log.Printf("ready %s in %.1fs: %s", id, time.Since(t0).Seconds(), title)
		if skip {
			mpvSend("playlist-next")
		}
	}
}

// Downloads shared between the browser prefetch and the mpv downloader:
// each track is downloaded once; a second caller waits for the first.
type dlEntry struct {
	done        chan struct{}
	path, title string
	err         error
}

var (
	dlMu sync.Mutex
	dls  = map[string]*dlEntry{}
)

func fetchTrack(ctx context.Context, id string) (string, string, error) {
	dlMu.Lock()
	e, ok := dls[id]
	if !ok {
		e = &dlEntry{done: make(chan struct{})}
		dls[id] = e
		go func() {
			e.path, e.title, e.err = download(context.Background(), id)
			if e.err != nil {
				dlMu.Lock()
				delete(dls, id)
				dlMu.Unlock()
			}
			close(e.done)
		}()
	}
	dlMu.Unlock()
	select {
	case <-e.done:
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
	if e.err == nil && !fileExists(e.path) {
		dlMu.Lock()
		delete(dls, id)
		dlMu.Unlock()
		return "", "", fmt.Errorf("file gone")
	}
	return e.path, e.title, e.err
}

// Delete a downloaded track (and forget it so it can be fetched again).
func dropFile(path string) {
	os.Remove(path)
	dlMu.Lock()
	for id, e := range dls {
		if e.path == path {
			delete(dls, id)
		}
	}
	dlMu.Unlock()
}

func dropID(id string) {
	dlMu.Lock()
	e, ok := dls[id]
	dlMu.Unlock()
	if !ok {
		return
	}
	go func() {
		<-e.done // if still downloading, delete once finished
		if e.path != "" {
			dropFile(e.path)
		}
	}()
}

func clearCache() {
	dlMu.Lock()
	dls = map[string]*dlEntry{}
	dlMu.Unlock()
	os.RemoveAll(cacheDir)
	os.MkdirAll(cacheDir, 0o700)
}

// mpv option value that may contain commas/quotes: %len%text
func mpvOptStr(s string) string { return fmt.Sprintf("%%%d%%%s", len(s), s) }

func download(ctx context.Context, id string) (path, title string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	args := []string{"--no-warnings", "-q", "--no-progress", "--no-simulate",
		"-4", "-f", "bestaudio/best",
		"-o", filepath.Join(cacheDir, "%(id)s.%(ext)s"),
		"-O", "%(artist,uploader|)s\t%(title)s",
		"-O", "after_move:%(filepath)s"}
	args = append(args, jsRuntimeArgs()...)
	if fileExists(cookieFile) {
		args = append(args, "--cookies", cookieFile)
	}
	args = append(args, "https://music.youtube.com/watch?v="+id)
	out, err := exec.CommandContext(ctx, ytdlPath(), args...).Output()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil || len(lines) < 2 {
		return "", "", fmt.Errorf("yt-dlp: %v %q", err, out)
	}
	path = lines[len(lines)-1]
	at := strings.SplitN(lines[0], "\t", 2)
	title = at[len(at)-1]
	if len(at) == 2 && at[0] != "" && !strings.Contains(title, at[0]) {
		title = at[0] + " — " + title
	}
	if !fileExists(path) {
		return "", "", fmt.Errorf("no file %s", path)
	}
	return path, title, nil
}

func (a *app) stopMpv() {
	a.mu.Lock()
	cmd := a.mpv
	ss := a.sess
	a.mpv = nil
	a.sess = nil
	a.mu.Unlock()
	if ss != nil {
		ss.cancel()
		ss.mu.Lock()
		var drop []string
		for i, f := range ss.files {
			if f != "" && i != ss.pos { // current one is what the browser will play
				drop = append(drop, f)
			}
		}
		ss.mu.Unlock()
		for _, f := range drop {
			dropFile(f)
		}
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	mpvSend("quit")
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cmd.Process.Kill()
	}
}

const (
	likeGesture = 8                // pause/play toggles (4 pauses + 4 resumes)...
	likeWindow  = 10 * time.Second // ...within this time
)

// Persistent IPC connection: titles and current playlist position.
func (a *app) mpvEvents(ss *session) {
	var c net.Conn
	var err error
	for i := 0; i < 50; i++ {
		if c, err = net.Dial("unix", mpvSock); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		return
	}
	defer c.Close()
	go func() { <-ss.ctx.Done(); c.Close() }()
	fmt.Fprintln(c, `{"command":["observe_property",1,"media-title"]}`)
	fmt.Fprintln(c, `{"command":["observe_property",2,"playlist-pos"]}`)
	fmt.Fprintln(c, `{"command":["observe_property",3,"pause"]}`)
	var toggles []time.Time
	var likedAt time.Time
	pauseSeen := false
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var ev struct {
			Event string `json:"event"`
			Name  string `json:"name"`
			Data  any    `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Event == "file-loaded" {
			ss.mu.Lock()
			r := ss.resetStart
			ss.resetStart = false
			ss.mu.Unlock()
			if r {
				fmt.Fprintln(c, `{"command":["set_property","start","none"]}`)
			}
			continue
		}
		if ev.Event != "property-change" {
			continue
		}
		switch ev.Name {
		case "pause":
			// pause/play pressed likeGesture times within likeWindow = like.
			// After a like, presses are ignored for likeWindow, so pressing
			// 11-12 times does not like twice.
			if !pauseSeen { // first event is just the initial value
				pauseSeen = true
				continue
			}
			now := time.Now()
			if now.Sub(likedAt) < likeWindow {
				continue
			}
			toggles = append(toggles, now)
			for len(toggles) > 0 && now.Sub(toggles[0]) > likeWindow {
				toggles = toggles[1:]
			}
			if len(toggles) >= likeGesture {
				toggles = nil
				likedAt = now
				go func() {
					time.Sleep(300 * time.Millisecond)
					mpvSend("set_property", "pause", false)
					a.likeCurrent()
				}()
			}
		case "media-title":
			if s, ok := ev.Data.(string); ok && s != "" && !strings.HasPrefix(s, "/") {
				a.setTitle("♪ " + s)
			}
		case "playlist-pos":
			if f, ok := ev.Data.(float64); ok {
				ss.mu.Lock()
				ss.pos = int(f)
				// keep previous, current and the ones ahead; delete older
				var drop []string
				for i := 0; i < ss.pos-1 && i < len(ss.files); i++ {
					if ss.files[i] != "" {
						drop = append(drop, ss.files[i])
						ss.files[i] = ""
					}
				}
				ss.mu.Unlock()
				for _, f := range drop {
					dropFile(f)
				}
			}
		}
	}
}

func mpvSend(args ...any) (json.RawMessage, error) {
	c, err := net.DialTimeout("unix", mpvSock, time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	b, _ := json.Marshal(map[string]any{"command": args, "request_id": 7})
	c.Write(append(b, '\n'))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m struct {
			RequestID int             `json:"request_id"`
			Data      json.RawMessage `json:"data"`
			Error     string          `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.RequestID == 7 {
			if m.Error != "success" {
				return nil, fmt.Errorf("mpv: %s", m.Error)
			}
			return m.Data, nil
		}
	}
	return nil, fmt.Errorf("mpv: no reply")
}

// Where mpv is now (to hand over to the browser).
func (a *app) mpvState() (track, bool) {
	a.mu.Lock()
	running := a.mpv != nil
	list := a.last.List
	a.mu.Unlock()
	if !running {
		return track{}, false
	}
	var t track
	if r, err := mpvSend("get_property", "path"); err == nil {
		var p string
		json.Unmarshal(r, &p)
		if strings.HasPrefix(p, cacheDir) {
			b := filepath.Base(p)
			t.ID = strings.TrimSuffix(b, filepath.Ext(b))
		} else if u, err := url.Parse(p); err == nil {
			t.ID = u.Query().Get("v")
			if l := u.Query().Get("list"); l != "" {
				list = l
			}
		}
	}
	if r, err := mpvSend("get_property", "time-pos"); err == nil {
		json.Unmarshal(r, &t.T)
	} else {
		// still loading: keep the known position instead of 0
		a.mu.Lock()
		if a.last.ID == t.ID {
			t.T = a.last.T
		}
		a.mu.Unlock()
	}
	if r, err := mpvSend("get_property", "pause"); err == nil {
		var p bool
		json.Unmarshal(r, &p)
		t.Playing = !p
	}
	if r, err := mpvSend("get_property", "media-title"); err == nil {
		json.Unmarshal(r, &t.Title)
	}
	if t.Title == "" || strings.HasPrefix(t.Title, "/") {
		a.mu.Lock()
		if a.last.ID == t.ID {
			t.Title = a.last.Title
		}
		a.mu.Unlock()
	}
	t.List = list
	return t, t.ID != ""
}

func lastFile() string { return filepath.Join(dataDir, "last.json") }

func saveLast(t track) {
	if t.ID == "" {
		return
	}
	b, _ := json.Marshal(t)
	tmp := lastFile() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, lastFile())
	}
}

func loadLast() track {
	var t track
	if b, err := os.ReadFile(lastFile()); err == nil {
		json.Unmarshal(b, &t)
	}
	return t
}

func (a *app) control(mpvCmd, mpvArg, browserJS string) {
	a.mu.Lock()
	hasMpv, hasBrowser := a.mpv != nil, a.browser != nil
	a.mu.Unlock()
	if hasMpv {
		if mpvArg != "" {
			mpvSend(mpvCmd, mpvArg)
		} else {
			mpvSend(mpvCmd)
		}
	} else if hasBrowser {
		cdpEval(browserJS)
	}
}

// Next track; in mpv, if it is not downloaded yet, skip as soon as it is.
func (a *app) next() {
	a.mu.Lock()
	ss := a.sess
	a.mu.Unlock()
	if ss != nil {
		ss.mu.Lock()
		atEnd := ss.pos >= ss.dl-1
		if atEnd {
			ss.skipNext = true
		}
		ss.mu.Unlock()
		if atEnd {
			return
		}
	}
	a.control("playlist-next", "", `movie_player.nextVideo()`)
}

func (a *app) setTitle(s string) {
	if A.mTitle == nil {
		return
	}
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60]) + "…"
	}
	A.mTitle.SetTitle(s)
	systray.SetTooltip("YouTube Music\n" + s)
}

// ---------- icon ----------

// Tray icon: white music note on a teal rounded square (own design).
func makeIcon() []byte {
	const n = 64
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	bg := color.RGBA{0x0f, 0x9d, 0x8a, 0xff}
	fg := color.RGBA{0xff, 0xff, 0xff, 0xff}
	in := func(x, y, x0, y0, x1, y1, r float64) bool { // rounded rect
		cx := math.Max(x0+r, math.Min(x, x1-r))
		cy := math.Max(y0+r, math.Min(y, y1-r))
		return math.Hypot(x-cx, y-cy) <= r
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			if !in(px, py, 2, 2, 62, 62, 14) {
				continue
			}
			img.Set(x, y, bg)
			head := math.Hypot((px-25)/9, (py-45)/7) <= 1        // note head
			stem := px >= 31 && px <= 35 && py >= 14 && py <= 45 // stem
			flag := px >= 35 && px <= 47 && py >= 14+(px-35)*0.5 && py <= 21+(px-35)*0.9
			if head || stem || flag {
				img.Set(x, y, fg)
			}
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

// Commands accepted from "ytm-tray <command>" (bind them to global hotkeys).
var commands map[string]func()

func init() {
	commands = map[string]func(){
		"open": func() { A.openBrowser() },
		"toggle": func() {
			A.control("cycle", "pause", `movie_player.getPlayerState()==1?movie_player.pauseVideo():movie_player.playVideo()`)
		},
		"next":    func() { A.next() },
		"prev":    func() { A.control("playlist-prev", "", `movie_player.previousVideo()`) },
		"like":    func() { A.likeCurrent() },
		"dislike": func() { A.dislikeCurrent() },
	}
}

func commandNames() []string {
	return []string{"open", "toggle", "next", "prev", "like", "dislike"}
}
