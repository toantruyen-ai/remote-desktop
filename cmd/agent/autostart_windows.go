//go:build windows

package main

import (
	"encoding/binary"
	"encoding/xml"
	"os/exec"
	"os/user"
	"strings"
	"time"
	"unicode/utf16"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"remotewm/internal/winhost"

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
//
// Run as administrator, it creates a Task Scheduler task with the highest
// privileges, so the agent can also control admin apps (Windows blocks input
// from a normal program into an admin window). Otherwise it falls back to the
// per-user Run key. It reports whether the elevated task was installed.
func installAutostart() (elevated bool, err error) {
	if err := saveConfig(); err != nil {
		return false, err
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	if winhost.SelfElevated() {
		if err := createTask(exe); err != nil {
			return false, fmt.Errorf("create scheduled task: %w", err)
		}
		removeRunKey() // the task replaces it; avoid starting twice
		return true, nil
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return false, err
	}
	defer k.Close()
	return false, k.SetStringValue(runValue, fmt.Sprintf(`"%s" -background`, exe))
}

func uninstallAutostart() error {
	if err := removeRunKey(); err != nil {
		return err
	}
	if taskExists() {
		if out, err := exec.Command("schtasks", "/Delete", "/TN", taskName, "/F").CombinedOutput(); err != nil {
			return fmt.Errorf("delete scheduled task (run as administrator?): %v: %s", err, out)
		}
	}
	if err := os.Remove(configPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func removeRunKey() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return nil // key missing: nothing to remove
	}
	defer k.Close()
	if err := k.DeleteValue(runValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

const taskName = "remotewm-agent"

func taskExists() bool {
	return exec.Command("schtasks", "/Query", "/TN", taskName).Run() == nil
}

// createTask registers a logon task through an XML definition, because the
// plain schtasks flags keep bad defaults for a long-running agent: it would be
// killed after 3 days, not started on battery, and run at low priority.
func createTask(exe string) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	var x strings.Builder
	esc := func(s string) string {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	fmt.Fprintf(&x, `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>remotewm agent: remote control from the Mac</Description></RegistrationInfo>
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled><UserId>%[1]s</UserId><Delay>PT5S</Delay></LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%[1]s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>%[2]s</Command><Arguments>-background</Arguments></Exec>
  </Actions>
</Task>
`, esc(u.Username), esc(exe))

	// schtasks wants the XML file in UTF-16 with a byte-order mark.
	u16 := utf16.Encode([]rune(x.String()))
	data := make([]byte, 2+2*len(u16))
	data[0], data[1] = 0xFF, 0xFE
	for i, c := range u16 {
		binary.LittleEndian.PutUint16(data[2+2*i:], c)
	}
	f, err := os.CreateTemp("", "remotewm-task-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	f.Close()

	out, err := exec.Command("schtasks", "/Create", "/TN", taskName, "/XML", f.Name(), "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// startTask launches the installed task now, so the agent runs in the
// background with admin rights without waiting for the next logon.
func startTask() error {
	out, err := exec.Command("schtasks", "/Run", "/TN", taskName).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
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

// stopOtherAgents ends older copies of this program (e.g. one started from the
// Run key) so the new one can take the port.
func stopOtherAgents() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exec.Command("taskkill", "/F", "/IM", filepath.Base(exe),
		"/FI", fmt.Sprintf("PID ne %d", os.Getpid())).Run()
	time.Sleep(500 * time.Millisecond) // let Windows release the port
}
