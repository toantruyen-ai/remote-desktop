//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValue   = "remotewm-agent"
)

// savedConfig is stored in %AppData%\remotewm\config.json. The password is
// encrypted with DPAPI, so only this Windows user on this machine can read it.
type savedConfig struct {
	Listen            string  `json:"listen"`
	FPS               int     `json:"fps"`
	Quality           int     `json:"quality"`
	Scale             float64 `json:"scale"`
	PasswordProtected string  `json:"password_dpapi"`
}

func appDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "remotewm")
}

func configPath() string { return filepath.Join(appDir(), "config.json") }

func saveConfig() error {
	enc, err := dpapiProtect([]byte(*password))
	if err != nil {
		return fmt.Errorf("encrypt password: %w", err)
	}
	cfg := savedConfig{
		Listen: *listenAddr, FPS: *fps, Quality: *quality, Scale: *scale,
		PasswordProtected: base64.StdEncoding.EncodeToString(enc),
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.MkdirAll(appDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(configPath(), data, 0o600)
}

// loadConfig fills in every flag the user did not pass on the command line
// from the saved config, if there is one.
func loadConfig(explicit map[string]bool) error {
	data, err := os.ReadFile(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg savedConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("%s: %w", configPath(), err)
	}
	if !explicit["listen"] && cfg.Listen != "" {
		*listenAddr = cfg.Listen
	}
	if !explicit["fps"] && cfg.FPS > 0 {
		*fps = cfg.FPS
	}
	if !explicit["quality"] && cfg.Quality > 0 {
		*quality = cfg.Quality
	}
	if !explicit["scale"] && cfg.Scale > 0 {
		*scale = cfg.Scale
	}
	if !explicit["password"] && *password == "" && cfg.PasswordProtected != "" {
		enc, err := base64.StdEncoding.DecodeString(cfg.PasswordProtected)
		if err != nil {
			return err
		}
		pw, err := dpapiUnprotect(enc)
		if err != nil {
			return fmt.Errorf("decrypt saved password: %w", err)
		}
		*password = string(pw)
	}
	return nil
}

// installAutostart saves the settings and registers the agent to start at logon.
func installAutostart() error {
	if err := saveConfig(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(runValue, fmt.Sprintf(`"%s" -background`, exe))
}

func uninstallAutostart() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(runValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	if err := os.Remove(configPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// goBackground detaches from the console window and logs to a file instead.
func goBackground() {
	os.MkdirAll(appDir(), 0o700)
	logPath := filepath.Join(appDir(), "agent.log")
	// Keep the log small: start over once it passes 5 MB.
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 5<<20 {
		os.Rename(logPath, logPath+".old")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		log.SetOutput(f)
	} else {
		log.SetOutput(io.Discard)
	}
	windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole").Call()
}

func dpapiProtect(data []byte) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

func dpapiUnprotect(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
