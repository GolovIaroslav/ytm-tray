package main

import (
	"os"
	"os/exec"
	"strings"
)

// UI language: YTM_LANG=ru|en, otherwise Russian if the system locale is Russian.
var ru = func() bool {
	for _, k := range []string{"YTM_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			return strings.HasPrefix(v, "ru")
		}
	}
	return false
}()

func tr(en, rus string) string {
	if ru {
		return rus
	}
	return en
}

// Chromium-based browser for the app window. Override with YTM_BROWSER.
func browserPath() string {
	if b := os.Getenv("YTM_BROWSER"); b != "" {
		return b
	}
	for _, b := range []string{"chromium", "chromium-browser", "google-chrome-stable",
		"google-chrome", "brave", "brave-browser", "vivaldi"} {
		if p, err := exec.LookPath(b); err == nil {
			return p
		}
	}
	return "chromium"
}

// JavaScript runtime yt-dlp needs for YouTube (deno is its default).
func jsRuntimeArgs() []string {
	for _, r := range []string{"deno", "node", "bun"} {
		if _, err := exec.LookPath(r); err == nil {
			return []string{"--js-runtimes", r}
		}
	}
	return nil
}
