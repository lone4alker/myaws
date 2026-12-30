// Package s3 serves the S3 REST API at /bucket/key.
package s3

import (
	"crypto/rand"
	"encoding/xml"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type service struct {
	meta  meta
	blobs blobStore
	log   *slog.Logger
}

// New returns the S3 handler for the data in dir. No http.ServeMux: it redirects keys with "//" or "..".
func New(dir string, log *slog.Logger) http.Handler {
	s := newService(dir, log)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		w.Header().Set("x-amz-request-id", id)
		if err := s.serve(w, r); err != nil {
			s.writeError(w, r, id, err)
		}
	})
}

func newService(dir string, log *slog.Logger) *service {
	s := &service{
		meta:  meta{path: filepath.Join(dir, "meta.db"), timeout: 5 * time.Second},
		blobs: blobStore{dir: dir},
		log:   log,
	}
	s.blobs.removeStale(time.Hour) // the gateway starts s3d for each request, so this runs often
	return s
}

func (s *service) serve(w http.ResponseWriter, r *http.Request) error {
	bucket, key, err := splitPath(r.URL.EscapedPath())
	if err != nil {
		return errInvalidURI
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return errInvalidURI // r.URL.Query() drops a broken pair, so a broken prefix would list the whole bucket
	}
	if err := checkHeaders(r.Header); err != nil {
		return err
	}
	if key != "" {
		if err := checkKey(key); err != nil {
			return err // for every method: a 0 byte ends the key in tableVersions
		}
	}
	var methods map[string]func() error // what the resource supports; a 405 names them
	switch {
	case bucket == "" && key != "":
		return errInvalidBucketName // "//b/k" is not "/b/k"
	case bucket != "" && key == "" && r.Method == http.MethodGet && q.Get("list-type") == "2":
		return s.listObjects(w, r, bucket)
	case bucket != "" && key == "" && r.Method == http.MethodGet && q.Has("versions"):
		return s.listVersions(w, r, bucket)
	case bucket != "" && key == "" && q.Has("versioning"):
		methods = map[string]func() error{
			http.MethodGet: func() error { return s.getVersioning(w, r, bucket) },
			http.MethodPut: func() error { return s.putVersioning(r, bucket) },
		}
	case key != "" && r.Method == http.MethodPost && q.Has("uploads"):
		return s.createUpload(w, r, bucket, key)
	case key != "" && q.Has("uploadId"):
		id := q.Get("uploadId")
		methods = map[string]func() error{
			http.MethodGet:    func() error { return s.listParts(w, r, bucket, key, id) },
			http.MethodPut:    func() error { return s.uploadPart(w, r, bucket, key, id, q.Get("partNumber")) },
			http.MethodPost:   func() error { return s.completeUpload(w, r, bucket, key, id) },
			http.MethodDelete: func() error { return s.abortUpload(w, r, bucket, key, id) },
		}
	case key != "" && q.Has("versionId"):
		id := q.Get("versionId")
		if id == "" {
			return errInvalidVersion
		}
		get := func() error { return s.getObject(w, r, bucket, key, id) }
		methods = map[string]func() error{
			http.MethodGet: get, http.MethodHead: get,
			http.MethodDelete: func() error { return s.deleteObject(w, r, bucket, key, id) },
		}
	case r.URL.RawQuery != "":
		return errNotImplemented // other subresources do not exist, so "PUT /b?acl" cannot create a bucket
	case bucket == "":
		methods = map[string]func() error{http.MethodGet: func() error { return s.listBuckets(w, r) }}
	case key == "":
		methods = map[string]func() error{
			http.MethodGet:    func() error { return errNotImplemented }, // ListObjects V1; V2 needs ?list-type=2
			http.MethodHead:   func() error { return s.headBucket(r, bucket) },
			http.MethodPut:    func() error { return s.createBucket(w, r, bucket) },
			http.MethodDelete: func() error { return s.deleteBucket(w, r, bucket) },
		}
	default:
		put := s.putObject
		if r.Header.Get(copySource) != "" {
			put = s.copyObject
		}
		get := func() error { return s.getObject(w, r, bucket, key, "") }
		methods = map[string]func() error{
			http.MethodGet: get, http.MethodHead: get,
			http.MethodPut:    func() error { return put(w, r, bucket, key) },
			http.MethodDelete: func() error { return s.deleteObject(w, r, bucket, key, "") },
		}
	}
	if serve, ok := methods[r.Method]; ok {
		return serve()
	}
	w.Header().Set("Allow", strings.Join(slices.Sorted(maps.Keys(methods)), ", "))
	return errMethodNotAllowed
}

// checkHeaders refuses each x-amz-* header that s3d does not support: a 200 would say that it worked.
func checkHeaders(h http.Header) error {
	for name := range h {
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "x-amz-") && !strings.HasPrefix(name, metaPrefix) && name != copySource && name != metaDirective {
			return errNotImplemented
		}
	}
	return nil
}

// splitPath splits before it decodes: "/b/a%2Fc" is bucket "b", key "a/c".
func splitPath(escaped string) (string, string, error) {
	b, k, _ := strings.Cut(strings.TrimPrefix(escaped, "/"), "/")
	bucket, berr := url.PathUnescape(b)
	key, kerr := url.PathUnescape(k)
	return bucket, key, errors.Join(berr, kerr)
}

// reply sends v as XML, or returns the error of the transaction that filled v.
func reply(w http.ResponseWriter, err error, v any) error {
	if err == nil {
		writeXML(w, http.StatusOK, v)
	}
	return err
}

func writeXML(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(v)
}
