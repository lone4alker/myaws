package tui

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"time"

	"myaws/internal/client"
)

// hints are short TUI texts for the wire errors that a TUI action can get.
var hints = map[string]string{
	"BucketAlreadyOwnedByYou": "the bucket exists",
	"BucketNotEmpty":          "the bucket still has objects or old versions",
	"EntityTooLarge":          "the file is too large",
	"InvalidBucketName":       "use 3 to 63 lowercase letters, digits, dots and hyphens",
	"InvalidRequest":          "to copy an object onto itself, change its type or metadata",
	"KeyTooLongError":         "the key is too long",
	"MetadataTooLarge":        "the metadata is too large",
	"NoSuchBucket":            "the bucket does not exist",
	"NoSuchKey":               "the object does not exist",
	"NoSuchVersion":           "the version does not exist",
	"NotImplemented":          "s3d is older than the TUI: restart the gateway", // the TUI sends only requests that its own s3d serves
	"PreconditionFailed":      "the object changed: try again",
}

// brief is err in a few words: the TUI drops the method, the path, the HTTP status and the request ID.
func brief(err error) string {
	e, ok := errors.AsType[*client.Error](err)
	if !ok {
		return client.Printable(err.Error())
	}
	return cmp.Or(hints[e.Code], e.Code, http.StatusText(e.Status))
}

// versionNote names the new version of a write; a bucket that never had versioning gives none.
func versionNote(id string) string {
	if id == "" {
		return ""
	}
	return " · version " + client.Printable(id)
}

func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	f, unit := float64(n), ""
	for _, u := range []string{"KiB", "MiB", "GiB", "TiB"} {
		f, unit = f/1024, u
		if f < 1024 {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", f, unit)
}

// ago is t as the time before now, such as "3h ago"; the details pane shows the full time.
func ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return ""
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo ago", int(d.Hours()/24/30))
	}
	return fmt.Sprintf("%dy ago", int(d.Hours()/24/365))
}
