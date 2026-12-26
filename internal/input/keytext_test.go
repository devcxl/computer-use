package input

import (
	"context"
	"strings"
	"testing"
)

func TestKeyComboForChar(t *testing.T) {
	cases := map[rune]string{
		'a':  "a",
		'Z':  "shift+z",
		'7':  "7",
		' ':  "space",
		'!':  "shift+1",
		'?':  "shift+slash",
		'+':  "plus",
		'\n': "enter",
		'\t': "tab",
		'.':  "period",
	}
	for r, want := range cases {
		got, err := KeyComboForChar(r)
		if err != nil || got != want {
			t.Errorf("KeyComboForChar(%q) = %q, %v; want %q", r, got, err, want)
		}
	}
	if _, err := KeyComboForChar('中'); err == nil {
		t.Fatal("expected error for non-ASCII character")
	}
}

func TestTypeTextKeys(t *testing.T) {
	be := &fakeBackend{}
	if err := TypeTextKeys(context.Background(), be, "Baidu 1!"); err != nil {
		t.Fatalf("TypeTextKeys: %v", err)
	}
	want := []string{"shift+b", "a", "i", "d", "u", "space", "1", "shift+1"}
	if strings.Join(be.keys, "|") != strings.Join(want, "|") {
		t.Fatalf("keys = %v, want %v", be.keys, want)
	}
	if err := TypeTextKeys(context.Background(), be, "中文"); err == nil {
		t.Fatal("expected error for non-ASCII text")
	}
}
