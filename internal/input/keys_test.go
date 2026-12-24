package input

import "testing"

func TestNormalizeCombo(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"ctrl+c", "ctrl+c", false},
		{"Shift+Control+V", "ctrl+shift+v", false},
		{"Cmd+L", "super+l", false},
		{"Return", "enter", false},
		{"Escape", "esc", false},
		{"alt+F4", "alt+f4", false},
		{"Super_L+f12", "super+f12", false},
		{"PageUp", "page_up", false},
		{"ctrl+ctrl+a", "ctrl+a", false},
		{"ctrl++", "ctrl+plus", false},
		{"+", "plus", false},
		{"ctrl+plus", "ctrl+plus", false},
		{" ", "space", false},
		{"ctrl+ ", "ctrl+space", false},
		{"super", "super", false},
		{"", "", true},
		{"ctrl+a+b", "", true},
		{"ctrl+nonexistent_key", "", true},
	}

	for _, tc := range tests {
		got, err := NormalizeCombo(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("NormalizeCombo(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeCombo(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
