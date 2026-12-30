package s3

import (
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	bucketName   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	reservedName = regexp.MustCompile(`\.\.|^(xn--|sthree-|amzn-s3-demo-)|(-s3alias|--ol-s3|\.mrap|--x-s3|--table-s3)$`)
)

// checkKey applies the S3 key rule: 1 to 1024 bytes of UTF-8, here without the characters that a list in XML cannot carry.
func checkKey(k string) error {
	switch {
	case len(k) > 1024:
		return errKeyTooLong
	case !utf8.ValidString(k):
		return errInvalidURI
	case strings.ContainsFunc(k, notInXML):
		return errInvalidKey
	}
	return nil
}

// notInXML tells if XML 1.0 forbids r; the 0 byte also ends a key in tableVersions.
func notInXML(r rune) bool {
	return r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF
}

// validBucketName applies the S3 bucket naming rules.
func validBucketName(n string) bool {
	_, err := netip.ParseAddr(n)
	isIP := err == nil
	return bucketName.MatchString(n) && !reservedName.MatchString(n) && !isIP
}
