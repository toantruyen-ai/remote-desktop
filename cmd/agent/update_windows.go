//go:build windows

package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// version is the build number, set by the release workflow with
// -ldflags "-X main.version=N". Local builds are "dev" and never self-update.
var version = "dev"

const updateInterval = 10 * time.Minute

// updateState describes, in plain ASCII for the viewer, whether this build
// updates itself.
func updateState() string {
	switch {
	case *noUpdate:
		return "tat (-no-update)"
	case version == "dev":
		return "KHONG - ban build tay, hay cai agent.exe tu trang Releases"
	}
	return "bat"
}

// assetName is the release file for this CPU.
func assetName() string {
	if runtime.GOARCH == "arm64" {
		return "agent-arm64.exe"
	}
	return "agent.exe"
}

type release struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// autoUpdate checks GitHub Releases periodically and, when a newer build is
// published, replaces agent.exe and restarts into it. stop is called first to
// release the listening port.
func autoUpdate(repo string, stop func()) {
	cur, err := strconv.Atoi(version)
	if err != nil {
		log.Printf("update: local build (%s), automatic updates are off", version)
		return
	}
	time.Sleep(30 * time.Second) // let startup settle
	for {
		if err := checkAndUpdate(repo, cur, stop); err != nil {
			log.Printf("update: %v", err)
		}
		time.Sleep(updateInterval)
	}
}

func checkAndUpdate(repo string, cur int, stop func()) error {
	client := &http.Client{Timeout: 5 * time.Minute}
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/"+repo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "remotewm-agent")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered %s (is the repo public?)", resp.Status)
	}
	var rel release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return err
	}
	latest, err := strconv.Atoi(strings.TrimPrefix(rel.TagName, "v"))
	if err != nil {
		return fmt.Errorf("unexpected release tag %q", rel.TagName)
	}
	if latest <= cur {
		return nil
	}

	var exeURL, sumsURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName():
			exeURL = a.URL
		case "SHA256SUMS":
			sumsURL = a.URL
		}
	}
	if exeURL == "" || sumsURL == "" {
		return fmt.Errorf("release %s lacks %s or SHA256SUMS", rel.TagName, assetName())
	}
	log.Printf("update: v%d -> v%d, downloading", cur, latest)

	want, err := expectedSum(client, sumsURL, assetName())
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	newPath := exe + ".new"
	if err := download(client, exeURL, newPath, want); err != nil {
		os.Remove(newPath)
		return err
	}

	// A running .exe cannot be overwritten on Windows, but it can be renamed.
	oldPath := exe + ".old"
	os.Remove(oldPath)
	if _, err := os.Stat(oldPath); err == nil {
		oldPath = fmt.Sprintf("%s.old-%d", exe, time.Now().Unix())
	}
	if err := os.Rename(exe, oldPath); err != nil {
		os.Remove(newPath)
		return fmt.Errorf("move current exe aside: %w", err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		os.Rename(oldPath, exe) // put the working version back
		return fmt.Errorf("install new exe: %w", err)
	}

	// Start the new version first: it retries until our port is free. If it
	// cannot start, roll back and keep running this version.
	cmd := exec.Command(exe, restartArgs()...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
	if err := cmd.Start(); err != nil {
		os.Remove(exe)
		os.Rename(oldPath, exe)
		return fmt.Errorf("start new version: %w (kept v%d)", err, cur)
	}
	log.Printf("update: started v%d (pid %d), handing over", latest, cmd.Process.Pid)
	notifyViewer(fmt.Sprintf("Agent dang cap nhat len ban v%d, tu ket noi lai sau vai giay...", latest))
	time.Sleep(500 * time.Millisecond)
	stop()
	os.Exit(0)
	return nil
}

// restartArgs keeps the current flags for the new process, except one-time
// actions, and makes sure it runs in the background.
func restartArgs() []string {
	var args []string
	bg := false
	for _, a := range os.Args[1:] {
		switch strings.TrimLeft(a, "-") {
		case "install", "uninstall":
			continue
		case "background":
			bg = true
		}
		args = append(args, a)
	}
	if !bg {
		args = append(args, "-background")
	}
	return args
}

func expectedSum(client *http.Client, url, name string) (string, error) {
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download SHA256SUMS: %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("no checksum for %s", name)
}

func download(client *http.Client, url, dst, wantSum string) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSum {
		return errors.New("checksum mismatch, update skipped")
	}
	return nil
}

// cleanupOldVersions removes executables left by a previous update. Called
// once the new version is up and listening.
func cleanupOldVersions() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	matches, _ := filepath.Glob(exe + ".old*")
	for _, m := range matches {
		for i := 0; i < 10; i++ { // the old process may still be exiting
			if os.Remove(m) == nil {
				break
			}
			time.Sleep(time.Second)
		}
	}
	os.Remove(exe + ".new")
}
