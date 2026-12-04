//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValue   = "remotewm-agent"
)

// savedConfig is stored in %AppData%\remotewm\config.json.
type savedConfig struct {
	Listen   string  `json:"listen"`
	FPS      int     `json:"fps"`
	Quality  int     `json:"quality"`
	Scale    float64 `json:"scale"`
	Password string  `json:"password"`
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
	cfg := savedConfig{
		Listen: *listenAddr, FPS: *fps, Quality: *quality, Scale: *scale,
		Password: *password,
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
	if !explicit["password"] && *password == "" {
		*password = cfg.Password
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
