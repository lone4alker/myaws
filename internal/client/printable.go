package client

import (
	"strconv"
	"strings"
	"unicode"
)

// Printable quotes server text that has characters a terminal acts on, such as
// ESC or a right-to-left mark in a key. The CLI and the TUI print keys through it.
func Printable(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsGraphic(r) }) {
		return strconv.QuoteToGraphic(s)
	}
	return s
}
