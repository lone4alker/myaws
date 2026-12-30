package s3

import (
	"net/netip"
	"strings"
	"unicode/utf8"
)

// checkKey applies the S3 key rule: 1 to 1024 bytes of UTF-8. A 0 byte ends a key in tableVersions, and XML cannot carry it.
func checkKey(k string) error {
	switch {
	case len(k) > 1024:
		return errKeyTooLong
	case !utf8.ValidString(k):
		return errInvalidURI
	case strings.ContainsRune(k, 0):
		return errInvalidKey
	}
	return nil
}

// validBucketName applies the S3 bucket naming rules.
func validBucketName(n string) bool {
	if len(n) < 3 || len(n) > 63 || strings.Contains(n, "..") {
		return false
	}
	if strings.ContainsFunc(n, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '-'
	}) {
		return false
	}
	if strings.Trim(n, ".-") != n { // starts or ends with "." or "-"
		return false
	}
	if _, err := netip.ParseAddr(n); err == nil {
		return false
	}
	for _, p := range []string{"xn--", "sthree-", "amzn-s3-demo-"} {
		if strings.HasPrefix(n, p) {
			return false
		}
	}
	for _, s := range []string{"-s3alias", "--ol-s3", ".mrap", "--x-s3", "--table-s3"} {
		if strings.HasSuffix(n, s) {
			return false
		}
	}
	return true
}
