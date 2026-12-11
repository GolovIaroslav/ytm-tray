package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const ytmOrigin = "https://music.youtube.com"

// Cookies of the app profile (Netscape cookies.txt; yt-dlp marks HttpOnly
// lines with a "#HttpOnly_" prefix).
func readCookies() map[string]string {
	ck := map[string]string{}
	f, err := os.Open(cookieFile)
	if err != nil {
		return ck
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		l := strings.TrimPrefix(sc.Text(), "#HttpOnly_")
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		p := strings.Split(l, "\t")
		if len(p) == 7 && strings.Contains(p[0], "youtube.com") {
			ck[p[5]] = p[6]
		}
	}
	return ck
}

// Rate a track through YouTube Music's own web API (same as the like/dislike
// buttons), authorised by the profile cookies — no browser needed.
// action: "like", "dislike" or "removelike".
func rateTrack(id, action string) error {
	ck := readCookies()
	if ck["SAPISID"] == "" {
		return fmt.Errorf("no login cookies: open the browser window and sign in")
	}
	ts := fmt.Sprint(time.Now().Unix())
	hash := func(name string) string {
		h := sha1.Sum([]byte(ts + " " + ck[name] + " " + ytmOrigin))
		return ts + "_" + hex.EncodeToString(h[:])
	}
	auth := "SAPISIDHASH " + hash("SAPISID")
	if ck["__Secure-1PAPISID"] != "" {
		auth += " SAPISID1PHASH " + hash("__Secure-1PAPISID")
	}
	if ck["__Secure-3PAPISID"] != "" {
		auth += " SAPISID3PHASH " + hash("__Secure-3PAPISID")
	}
	var cookie []string
	for k, v := range ck {
		cookie = append(cookie, k+"="+v)
	}
	body, _ := json.Marshal(map[string]any{
		"context": map[string]any{"client": map[string]any{
			"clientName": "WEB_REMIX", "clientVersion": "1.20251201.01.00", "hl": "en"}},
		"target": map[string]any{"videoId": id},
	})
	req, _ := http.NewRequest("POST", ytmOrigin+"/youtubei/v1/like/"+action+"?prettyPrint=false", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Origin", ytmOrigin)
	req.Header.Set("Origin", ytmOrigin)
	req.Header.Set("X-Goog-AuthUser", "0")
	req.Header.Set("Cookie", strings.Join(cookie, "; "))
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func playSound(name string) {
	p := "/usr/share/sounds/freedesktop/stereo/" + name + ".oga"
	if exec.Command("pw-play", p).Start() != nil {
		exec.Command("paplay", p).Start()
	}
}

func (a *app) currentID() string {
	if st, ok := a.mpvState(); ok {
		return st.ID
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last.ID
}

// Dislike what is playing, then skip to the next track (like the site does).
func (a *app) dislikeCurrent() {
	id := a.currentID()
	if id == "" {
		playSound("dialog-error")
		return
	}
	if err := rateTrack(id, "dislike"); err != nil {
		log.Printf("dislike %s: %v", id, err)
		playSound("dialog-error")
		return
	}
	log.Printf("disliked %s", id)
	playSound("complete")
	commands["next"]()
}

// Like whatever is playing now (mpv or browser) and confirm with a sound.
func (a *app) likeCurrent() {
	id := ""
	if st, ok := a.mpvState(); ok {
		id = st.ID
	} else {
		a.mu.Lock()
		id = a.last.ID
		a.mu.Unlock()
	}
	if id == "" {
		playSound("dialog-error")
		return
	}
	if err := rateTrack(id, "like"); err != nil {
		log.Printf("like %s: %v", id, err)
		playSound("dialog-error")
		return
	}
	log.Printf("liked %s", id)
	playSound("complete")
}
