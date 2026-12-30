package s3

import (
	"io"
	"maps"
	"net/http"
)

// contentWriter holds back a 412 or 416 of http.ServeContent, so that serve can send it as S3 XML.
type contentWriter struct {
	http.ResponseWriter
	err error
}

func (w *contentWriter) WriteHeader(status int) {
	switch status {
	case http.StatusPreconditionFailed:
		w.err = errPreconditionFailed
	case http.StatusRequestedRangeNotSatisfiable:
		w.err = errInvalidRange
	default:
		w.ResponseWriter.WriteHeader(status)
		return
	}
	// The other headers describe the object, and a Content-Encoding would break the XML.
	maps.DeleteFunc(w.Header(), func(name string, _ []string) bool { return name != "X-Amz-Request-Id" && name != "Content-Range" })
}

// Write drops the plain error text of ServeContent.
func (w *contentWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom keeps the sendfile of the server.
func (w *contentWriter) ReadFrom(r io.Reader) (int64, error) { return io.Copy(w.ResponseWriter, r) }
