//go:build windows

package winhost

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// SelfElevated reports whether the agent runs with administrator rights.
func SelfElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// InputBlocked reports whether Windows will silently drop our injected input
// because the foreground window belongs to a more privileged (admin) process
// than the agent (User Interface Privilege Isolation). It also returns that
// process's executable name for display.
func InputBlocked() (blocked bool, exe string) {
	if SelfElevated() {
		return false, ""
	}
	hwnd := windows.GetForegroundWindow()
	if hwnd == 0 {
		return false, ""
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil || pid == 0 {
		return false, ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false, ""
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) == nil {
		exe = filepath.Base(windows.UTF16ToString(buf[:size]))
	}

	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		// A non-admin process is normally refused the token of an admin one.
		return err == windows.ERROR_ACCESS_DENIED, exe
	}
	defer tok.Close()
	return tok.IsElevated(), exe
}
