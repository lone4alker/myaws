package s3

import (
	"encoding/xml"
	"net/http"
)

// apiError is an S3 error code and its HTTP status.
type apiError struct {
	code    string
	status  int
	message string
}

var (
	errInvalidURI     = &apiError{"InvalidURI", http.StatusBadRequest, "Couldn't parse the specified URI."}
	errNotImplemented = &apiError{"NotImplemented", http.StatusNotImplemented, "A header or request you provided implies functionality that is not implemented."}
)

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string
	Message   string
	RequestID string `xml:"RequestId"`
}

// writeError sends e as S3 XML; HEAD gets the status only.
func writeError(w http.ResponseWriter, r *http.Request, requestID string, e *apiError) {
	if r.Method == http.MethodHead {
		w.WriteHeader(e.status)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(e.status)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(errorBody{Code: e.code, Message: e.message, RequestID: requestID})
}
