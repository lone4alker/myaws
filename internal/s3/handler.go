// Package s3 serves the S3 REST API at /bucket/key.
package s3

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"strings"
)

// New returns the S3 handler. No http.ServeMux: it redirects keys with "//" or "..".
func New() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		w.Header().Set("x-amz-request-id", id)
		if _, _, err := splitPath(r.URL.EscapedPath()); err != nil {
			writeError(w, r, id, errInvalidURI)
			return
		}
		writeError(w, r, id, errNotImplemented)
	})
}

// splitPath splits before it decodes: "/b/a%2Fc" is bucket "b", key "a/c".
func splitPath(escaped string) (bucket, key string, err error) {
	b, k, _ := strings.Cut(strings.TrimPrefix(escaped, "/"), "/")
	if bucket, err = url.PathUnescape(b); err != nil {
		return "", "", err
	}
	if key, err = url.PathUnescape(k); err != nil {
		return "", "", err
	}
	return bucket, key, nil
}
