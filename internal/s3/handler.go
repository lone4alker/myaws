// Package s3 serves the S3 REST API at /bucket/key.
package s3

import (
	"crypto/rand"
	"encoding/xml"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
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
	s := &service{
		meta:  meta{path: filepath.Join(dir, "meta.db"), timeout: 5 * time.Second},
		blobs: blobStore{dir: dir},
		log:   log,
	}
	s.blobs.removeStale(time.Hour) // the gateway starts s3d for each request, so this runs often
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		w.Header().Set("x-amz-request-id", id)
		if err := s.serve(w, r); err != nil {
			writeError(w, r, id, toAPIError(err, s.log))
		}
	})
}

func (s *service) serve(w http.ResponseWriter, r *http.Request) error {
	bucket, key, err := splitPath(r.URL.EscapedPath())
	q := r.URL.Query()
	switch {
	case err != nil:
		return errInvalidURI
	case bucket != "" && key == "" && r.Method == http.MethodGet && q.Get("list-type") == "2":
		return s.listObjects(w, r, bucket)
	case bucket != "" && key == "" && r.Method == http.MethodGet && q.Has("versions"):
		return s.listVersions(w, r, bucket)
	case bucket != "" && key == "" && q.Has("versioning"):
		switch r.Method {
		case http.MethodPut:
			return s.putVersioning(r, bucket)
		case http.MethodGet:
			return s.getVersioning(w, r, bucket)
		}
	case key != "" && r.Method == http.MethodPost && q.Has("uploads"):
		return s.createUpload(w, r, bucket, key)
	case key != "" && q.Has("uploadId"):
		id := q.Get("uploadId")
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get(copySource) != "" {
				return errNotImplemented // UploadPartCopy; else the empty body becomes the part
			}
			return s.uploadPart(w, r, bucket, key, id, q.Get("partNumber"))
		case http.MethodPost:
			return s.completeUpload(w, r, bucket, key, id)
		case http.MethodDelete:
			return s.abortUpload(w, r, bucket, key, id)
		case http.MethodGet:
			return s.listParts(w, r, bucket, key, id)
		}
	case key != "" && q.Has("versionId"):
		id := q.Get("versionId")
		if id == "" {
			return errInvalidVersion
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return s.getObject(w, r, bucket, key, id)
		case http.MethodDelete:
			return s.deleteObject(w, r, bucket, key, id)
		}
	case r.URL.RawQuery != "":
		return errNotImplemented // other subresources do not exist, so "PUT /b?acl" cannot create a bucket
	case bucket == "":
		if r.Method == http.MethodGet {
			return s.listBuckets(w, r)
		}
	case key == "":
		switch r.Method {
		case http.MethodPut:
			return s.createBucket(w, r, bucket)
		case http.MethodHead:
			return s.headBucket(r, bucket)
		case http.MethodDelete:
			return s.deleteBucket(w, r, bucket)
		case http.MethodGet:
			return errNotImplemented // ListObjects V1; V2 needs ?list-type=2
		}
	default:
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get(copySource) != "" {
				return s.copyObject(w, r, bucket, key)
			}
			return s.putObject(w, r, bucket, key)
		case http.MethodGet, http.MethodHead:
			return s.getObject(w, r, bucket, key, "")
		case http.MethodDelete:
			return s.deleteObject(w, r, bucket, key, "")
		}
	}
	return errMethodNotAllowed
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

func writeXML(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(v)
}
