package xfer

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/fstest"
	"time"
)

func TestRoundTrip(t *testing.T) {
	src := fstest.MapFS{
		"a.txt":            {Data: []byte("hello")},
		"dir/b.bin":        {Data: make([]byte, 3*chunkSize+17)},
		"dir/sub/c.txt":    {Data: []byte("c")},
		"dir/sub/empty.md": {Data: nil},
	}
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "a.txt"), []byte("old"), 0o644) // forces "a (1).txt"

	done := make(chan [2]any, 1)
	r := &Receiver{Dir: dest, OnDone: func(n int, first string, err error) { done <- [2]any{n, err} }}
	items, err := ItemsFromFS(src)
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	n, err := Send(items, func(typ byte, p []byte) error {
		if !r.Handle(typ, p) {
			t.Fatalf("unhandled type %d", typ)
		}
		return nil
	}, func(d, total int64) { last = d })
	if err != nil || n != 4 {
		t.Fatalf("send: n=%d err=%v", n, err)
	}
	if last != int64(5+3*chunkSize+17+1) {
		t.Fatalf("progress ended at %d", last)
	}
	select {
	case res := <-done:
		if res[0].(int) != 4 || res[1] != nil {
			t.Fatalf("OnDone %v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnDone not called")
	}
	check := map[string]int{
		"a.txt": 3, "a (1).txt": 5, "dir/b.bin": 3*chunkSize + 17, "dir/sub/c.txt": 1, "dir/sub/empty.md": 0,
	}
	for name, size := range check {
		fi, err := os.Stat(filepath.Join(dest, name))
		if err != nil || fi.Size() != int64(size) {
			t.Errorf("%s: %v size=%v want %d", name, err, fi, size)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(dest, "**", "*.part")); len(m) != 0 {
		t.Errorf("leftover partial files: %v", m)
	}
}

func TestSafeParts(t *testing.T) {
	cases := map[string][]string{
		"../../etc/passwd":   {"etc", "passwd"},
		"/abs/x":             {"abs", "x"},
		`dir\..\..\win.ini`:  {"win.ini"},
		"a/./b//c":           {"a", "b", "c"},
		`we:ird*na?me<>.txt`: {"we_ird_na_me__.txt"},
	}
	for in, want := range cases {
		if got := SafeParts(in); !reflect.DeepEqual(got, want) {
			t.Errorf("SafeParts(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAbortRemovesPartial(t *testing.T) {
	dest := t.TempDir()
	r := &Receiver{Dir: dest}
	items, _ := ItemsFromFS(fstest.MapFS{"big.bin": {Data: make([]byte, 2*chunkSize)}})
	msgs := 0
	Send(items, func(typ byte, p []byte) error {
		msgs++
		r.Handle(typ, p)
		if msgs == 3 { // BatchStart, FileStart, first chunk
			r.Abort()
			return os.ErrClosed
		}
		return nil
	}, nil)
	entries, _ := os.ReadDir(dest)
	if len(entries) != 0 {
		t.Fatalf("expected empty dest after abort, got %v", entries)
	}
}
