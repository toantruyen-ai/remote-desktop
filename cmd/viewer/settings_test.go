package main

import "testing"

func TestSettingsRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	if got := loadSettings(); got != (settings{}) {
		t.Fatalf("fresh settings = %+v", got)
	}
	want := settings{Addr: "192.168.1.20:7070", Password: "pw"}
	if err := saveSettings(want); err != nil {
		t.Fatal(err)
	}
	if got := loadSettings(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNormalizeAddr(t *testing.T) {
	for in, want := range map[string]string{
		" 192.168.1.20 ": "192.168.1.20:7070",
		"10.0.0.5:9000":  "10.0.0.5:9000",
		"pc.local":       "pc.local:7070",
		"":               "",
	} {
		if got := normalizeAddr(in); got != want {
			t.Errorf("normalizeAddr(%q) = %q, want %q", in, got, want)
		}
	}
}
