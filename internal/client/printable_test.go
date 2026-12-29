package client

import "testing"

func TestPrintable(t *testing.T) {
	tests := []struct{ in, want string }{
		{"2024/cat.jpg", "2024/cat.jpg"},
		{"a b caf\u00e9", "a b caf\u00e9"},
		{"a\x1b[2Jb", `"a\x1b[2Jb"`},
		{"rtl\u202eb", `"rtl\u202eb"`},
		{"tab\there", `"tab\there"`},
	}
	for _, tt := range tests {
		if got := Printable(tt.in); got != tt.want {
			t.Errorf("Printable(%q): got %s, want %s", tt.in, got, tt.want)
		}
	}
}
