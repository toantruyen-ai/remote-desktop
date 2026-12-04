//go:build !windows

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "agent only runs on Windows. Build it with: GOOS=windows GOARCH=amd64 go build ./cmd/agent")
	os.Exit(1)
}
