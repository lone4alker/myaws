package s3

import (
	"strings"
	"testing"
)

func TestValidBucketName(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
	}{
		{"abc", true},
		{"my-bucket.2024", true},
		{strings.Repeat("a", 63), true},
		{"ab", false},
		{strings.Repeat("a", 64), false},
		{"Photos", false},
		{"bad_name", false},
		{"a b c", false},
		{"-abc", false},
		{"abc.", false},
		{"a..b", false},
		{"192.168.5.4", false},
		{"xn--abc", false},
		{"sthree-abc", false},
		{"abc-s3alias", false},
		{"abc--x-s3", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validBucketName(tt.name); got != tt.ok {
				t.Fatalf("validBucketName(%q) = %v, want %v", tt.name, got, tt.ok)
			}
		})
	}
}
