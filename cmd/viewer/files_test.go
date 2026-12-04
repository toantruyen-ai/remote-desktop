package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"remotewm/internal/proto"
	"remotewm/internal/xfer"
)

// TestFilesBothWays runs a minimal agent that stores uploads with
// xfer.Receiver and answers MsgFetchFiles by sending a folder back.
func TestFilesBothWays(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	winDir := t.TempDir()
	uploaded := make(chan int, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		proto.Write(conn, proto.MsgChallenge, make([]byte, 32))
		proto.Read(conn)
		proto.Write(conn, proto.MsgAuthOK, nil)
		recv := &xfer.Receiver{Dir: winDir, OnDone: func(n int, _ string, _ error) { uploaded <- n }}
		for {
			typ, p, err := proto.Read(conn)
			if err != nil {
				return
			}
			if recv.Handle(typ, p) {
				continue
			}
			if typ == proto.MsgFetchFiles {
				src := fstest.MapFS{"Report/q1.xlsx": {Data: bytes.Repeat([]byte("x"), 700_000)}}
				items, _ := xfer.ItemsFromFS(src)
				xfer.Send(items, func(typ byte, p []byte) error { return proto.Write(conn, typ, p) }, nil)
			}
		}
	}()

	c := newClient(ln.Addr().String(), "")
	c.recv.Dir = t.TempDir()
	go c.connectOnce()
	for !c.connected() {
		time.Sleep(5 * time.Millisecond)
	}

	// Mac → Windows (as if dropped onto the window).
	items, _ := xfer.ItemsFromFS(fstest.MapFS{"photo.jpg": {Data: make([]byte, 1_000_000)}, "notes.txt": {Data: []byte("hi")}})
	c.sendFiles(items)
	select {
	case n := <-uploaded:
		if n != 2 {
			t.Fatalf("agent saved %d files", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not finish")
	}
	if fi, err := os.Stat(filepath.Join(winDir, "photo.jpg")); err != nil || fi.Size() != 1_000_000 {
		t.Fatalf("photo.jpg on agent: %v %v", fi, err)
	}

	// Windows → Mac (Cmd+Shift+D).
	c.send(proto.MsgFetchFiles, nil)
	want := filepath.Join(c.recv.Dir, "Report", "q1.xlsx")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(want); err == nil && fi.Size() == 700_000 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("download did not arrive")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
