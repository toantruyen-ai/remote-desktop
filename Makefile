.PHONY: all viewer agent agent-arm64 test clean

all: viewer agent

# Viewer for the Mac (native arch). Needs Xcode command line tools (cgo).
viewer:
	go build -o dist/viewer ./cmd/viewer

# Agent for Windows x64, cross-compiled from the Mac (pure Go, no cgo).
# -H windowsgui would hide the console; we keep it to see logs and the fingerprint.
agent:
	GOOS=windows GOARCH=amd64 go build -o dist/agent.exe ./cmd/agent

agent-arm64:
	GOOS=windows GOARCH=arm64 go build -o dist/agent-arm64.exe ./cmd/agent

test:
	go vet ./... && GOOS=windows go vet ./... && go test ./...

clean:
	rm -rf dist
