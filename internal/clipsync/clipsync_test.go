package clipsync

import (
	"bytes"
	"testing"
)

func TestEncodeDecode(t *testing.T) {
	cases := []struct{ text, img []byte }{
		{[]byte("xin chào"), nil},
		{nil, []byte("\x89PNG...")},
		{[]byte("caption"), []byte("\x89PNG...")},
		{nil, nil},
	}
	for _, c := range cases {
		text, img, err := Decode(Encode(c.text, c.img))
		if err != nil || !bytes.Equal(text, c.text) || !bytes.Equal(img, c.img) {
			t.Errorf("round trip %q/%q -> %q/%q, %v", c.text, c.img, text, img, err)
		}
	}
}

func TestDecodeRejectsBadInput(t *testing.T) {
	for _, p := range [][]byte{nil, {0, 0}, {0, 0, 0, 9, 'a'}} {
		if _, _, err := Decode(p); err == nil {
			t.Errorf("Decode(%v) accepted bad input", p)
		}
	}
}

func TestHashSeparatesTextAndImage(t *testing.T) {
	if hash([]byte("ab"), []byte("c")) == hash([]byte("a"), []byte("bc")) {
		t.Fatal("text/image boundary not part of the hash")
	}
}
