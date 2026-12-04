.PHONY: all viewer app install agent agent-arm64 test clean

all: viewer agent

# Viewer for the Mac (native arch). Needs Xcode command line tools (cgo).
viewer:
	go build -o dist/viewer ./cmd/viewer

# Mac app: dist/RemoteWin.app (viewer + icon). Opened from Finder it asks for
# the agent IP once and remembers it.
app: viewer
	rm -rf dist/RemoteWin.app dist/AppIcon.iconset
	mkdir -p dist/RemoteWin.app/Contents/MacOS dist/RemoteWin.app/Contents/Resources dist/AppIcon.iconset
	cp packaging/Info.plist dist/RemoteWin.app/Contents/Info.plist
	cp dist/viewer dist/RemoteWin.app/Contents/MacOS/viewer
	go run ./packaging/mkicon dist/icon_1024.png
	for s in 16 32 128 256 512; do \
	  sips -z $$s $$s dist/icon_1024.png --out dist/AppIcon.iconset/icon_$${s}x$${s}.png >/dev/null && \
	  sips -z $$((s*2)) $$((s*2)) dist/icon_1024.png --out dist/AppIcon.iconset/icon_$${s}x$${s}@2x.png >/dev/null || exit 1; \
	done
	iconutil -c icns dist/AppIcon.iconset -o dist/RemoteWin.app/Contents/Resources/AppIcon.icns
	codesign --force --sign - dist/RemoteWin.app

# Copy the app into /Applications (overwrites an older copy).
install: app
	ditto dist/RemoteWin.app /Applications/RemoteWin.app
	@echo "Installed /Applications/RemoteWin.app"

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
