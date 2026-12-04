package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// settings is what the viewer remembers between launches, so the app can be
// opened from Finder without typing the agent address every time.
type settings struct {
	Addr     string `json:"addr"`
	Password string `json:"password,omitempty"`
}

func settingsPath() string {
	dir, err := os.UserConfigDir() // ~/Library/Application Support on macOS
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "remotewm", "viewer.json")
}

func loadSettings() settings {
	var s settings
	if p := settingsPath(); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			json.Unmarshal(b, &s)
		}
	}
	return s
}

func saveSettings(s settings) error {
	p := settingsPath()
	if p == "" {
		return errors.New("no config dir")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return os.WriteFile(p, b, 0o600) // holds the password
}

// normalizeAddr adds the default port when only a host was given.
func normalizeAddr(a string) string {
	a = strings.TrimSpace(a)
	if a == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(a); err != nil {
		return net.JoinHostPort(a, "7070")
	}
	return a
}

var errCanceled = errors.New("canceled")

// askText shows a native macOS input dialog. It returns errCanceled when the
// user presses Cancel.
func askText(prompt, def string, hidden bool) (string, error) {
	script := `display dialog "` + appleQuote(prompt) + `" default answer "` + appleQuote(def) +
		`" with title "RemoteWin" buttons {"Cancel", "OK"} default button "OK" cancel button "Cancel"`
	if hidden {
		script += " with hidden answer"
	}
	script = "activate\n" + script + "\ntext returned of result"
	out, err := exec.Command("osascript", "-e", script).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.Contains(string(ee.Stderr), "-128") {
			return "", errCanceled
		}
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func appleQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// askAddr asks for the agent address until a non-empty one is given.
func askAddr(def string) (string, error) {
	for {
		a, err := askText("Địa chỉ IP của máy Windows (agent), ví dụ 192.168.1.20:", def, false)
		if err != nil {
			return "", err
		}
		if a = normalizeAddr(a); a != "" {
			return a, nil
		}
	}
}
