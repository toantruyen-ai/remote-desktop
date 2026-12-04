// Package clipsync keeps the Mac and Windows clipboards in step: whatever is
// copied on one side (text and/or an image) can be pasted on the other.
//
// Both sides run the same Syncer. A change seen locally is read in full and
// sent; content received is written to the local clipboard. To avoid an echo
// loop, the Syncer ignores local changes for a short while after applying
// remote content, and never re-sends content identical to what it last sent
// or applied.
package clipsync

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"golang.design/x/clipboard"
)

const (
	// MaxText and MaxImage cap what is synced; larger content stays local.
	MaxText  = 4 << 20
	MaxImage = 24 << 20

	settle   = 300 * time.Millisecond  // wait for a copy to finish writing all its formats
	suppress = 2500 * time.Millisecond // ignore our own write being noticed by the watcher
)

// Init prepares the system clipboard. Call once before using a Syncer.
func Init() error { return clipboard.Init() }

// Syncer syncs one machine's clipboard with the peer through Send.
type Syncer struct {
	// Send delivers an encoded clipboard snapshot to the peer.
	Send func(payload []byte) error
	// Logf, if set, receives diagnostics.
	Logf func(format string, args ...any)

	mu            sync.Mutex
	lastHash      [32]byte
	suppressUntil time.Time
}

func (s *Syncer) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// Run watches the local clipboard until ctx is canceled and sends each new
// copy to the peer.
func (s *Syncer) Run(ctx context.Context) {
	changes := clipboard.Watch(ctx, clipboard.FmtText, clipboard.FmtImage)
	var timer *time.Timer
	var fire <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case d, ok := <-changes:
			if !ok {
				return
			}
			if d.Sensitive {
				continue // password managers mark secrets; never send them
			}
			// A single copy often changes several formats; read once it settles.
			if timer == nil {
				timer = time.NewTimer(settle)
			} else {
				timer.Reset(settle)
			}
			fire = timer.C
		case <-fire:
			fire = nil
			s.SendIfChanged(ctx)
		}
	}
}

// SendIfChanged sends the current clipboard unless it is what was last sent
// or received, or a remote write was just applied.
func (s *Syncer) SendIfChanged(ctx context.Context) {
	s.mu.Lock()
	quiet := time.Now().Before(s.suppressUntil)
	s.mu.Unlock()
	if quiet {
		return
	}
	if secret, _ := clipboard.Sensitive(ctx); secret {
		return
	}
	text, _ := clipboard.Read(ctx, clipboard.FmtText)
	img, _ := clipboard.Read(ctx, clipboard.FmtImage)
	if len(text) > MaxText {
		text = nil
	}
	if len(img) > MaxImage {
		s.logf("clipboard: image too large to sync (%d bytes)", len(img))
		img = nil
	}
	if len(text) == 0 && len(img) == 0 {
		return
	}
	h := hash(text, img)
	s.mu.Lock()
	if h == s.lastHash {
		s.mu.Unlock()
		return
	}
	s.lastHash = h
	s.mu.Unlock()
	if err := s.Send(Encode(text, img)); err != nil {
		s.logf("clipboard: send: %v", err)
	}
}

// Apply writes content received from the peer to the local clipboard.
func (s *Syncer) Apply(ctx context.Context, payload []byte) error {
	text, img, err := Decode(payload)
	if err != nil {
		return err
	}
	var opts []clipboard.Option
	if len(text) > 0 {
		opts = append(opts, clipboard.Item{Format: clipboard.FmtText, Bytes: text})
	}
	if len(img) > 0 {
		opts = append(opts, clipboard.Item{Format: clipboard.FmtImage, Bytes: img})
	}
	if len(opts) == 0 {
		return nil
	}
	s.mu.Lock()
	s.lastHash = hash(text, img)
	s.suppressUntil = time.Now().Add(suppress)
	s.mu.Unlock()
	_, err = clipboard.WriteAll(ctx, opts...)
	return err
}

// Encode packs a snapshot: [text length u32][text][PNG image].
func Encode(text, png []byte) []byte {
	b := make([]byte, 4, 4+len(text)+len(png))
	binary.BigEndian.PutUint32(b, uint32(len(text)))
	b = append(b, text...)
	return append(b, png...)
}

// Decode unpacks a snapshot made by Encode.
func Decode(p []byte) (text, png []byte, err error) {
	if len(p) < 4 {
		return nil, nil, errors.New("clipboard: short message")
	}
	n := binary.BigEndian.Uint32(p)
	if uint64(n) > uint64(len(p)-4) {
		return nil, nil, errors.New("clipboard: bad text length")
	}
	return p[4 : 4+n], p[4+n:], nil
}

func hash(text, img []byte) [32]byte {
	h := sha256.New()
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(text)))
	h.Write(n[:])
	h.Write(text)
	h.Write(img)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}
