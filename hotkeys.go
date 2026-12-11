package main

import (
	"log"

	"github.com/godbus/dbus/v5"
)

// Global hotkeys through KDE's kglobalaccel, the way KDE apps register them.
// They show up in System Settings → Shortcuts → "YouTube Music (ytm-tray)",
// where they can be changed. On other desktops this does nothing; bind
// "ytm-tray <command>" to a key in your desktop's settings instead.

const (
	qtCtrl      = 0x04000000
	qtMediaNext = 0x01000083
)

type hotkey struct {
	action   string // also the command name
	en, ru   string
	defaults []int32 // default key (Qt key code with modifiers); none = unassigned
}

var hotkeys = []hotkey{
	{"dislike", "Dislike and skip", "Дизлайк и дальше", []int32{qtCtrl | qtMediaNext}},
	{"like", "Like", "Лайк", nil},
	{"open", "Open browser", "Открыть браузер", nil},
}

type qtKeys struct{ Keys []int32 } // D-Bus (ai): one key sequence

func registerHotkeys() {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return
	}
	ga := conn.Object("org.kde.kglobalaccel", "/kglobalaccel")
	if ga.Call("org.freedesktop.DBus.Peer.Ping", 0).Err != nil {
		conn.Close()
		return // not KDE
	}
	const comp = "ytm-tray"
	for _, h := range hotkeys {
		id := []string{comp, h.action, "YouTube Music (ytm-tray)", tr(h.en, h.ru)}
		keys := []qtKeys{}
		if len(h.defaults) > 0 {
			keys = append(keys, qtKeys{h.defaults})
		}
		ga.Call("org.kde.KGlobalAccel.doRegister", 0, id)
		// 1 = IsDefault: remember the default; 2 = SetPresent: activate,
		// loading the user's own choice from KDE settings if there is one.
		ga.Call("org.kde.KGlobalAccel.setShortcutKeys", 0, id, keys, uint32(1))
		ga.Call("org.kde.KGlobalAccel.setShortcutKeys", 0, id, keys, uint32(2))
	}
	var path dbus.ObjectPath
	if err := ga.Call("org.kde.KGlobalAccel.getComponent", 0, comp).Store(&path); err != nil {
		log.Println("hotkeys:", err)
		conn.Close()
		return
	}
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(path),
		dbus.WithMatchInterface("org.kde.kglobalaccel.Component"),
		dbus.WithMatchMember("globalShortcutPressed"),
	); err != nil {
		log.Println("hotkeys:", err)
		conn.Close()
		return
	}
	ch := make(chan *dbus.Signal, 8)
	conn.Signal(ch)
	log.Println("hotkeys registered in KDE")
	go func() {
		for s := range ch {
			if len(s.Body) < 2 {
				continue
			}
			action, _ := s.Body[1].(string)
			if f, ok := commands[action]; ok {
				log.Println("hotkey:", action)
				go f()
			}
		}
	}()
}
