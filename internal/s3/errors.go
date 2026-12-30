package s3

import (
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
)

// apiError is an S3 error code and its HTTP status.
type apiError struct {
	code    string
	status  int
	message string
}

func (e *apiError) Error() string { return e.code }

var (
	errInvalidURI              = &apiError{"InvalidURI", http.StatusBadRequest, "Couldn't parse the specified URI."}
	errInvalidBucketName       = &apiError{"InvalidBucketName", http.StatusBadRequest, "The specified bucket is not valid."}
	errNoSuchBucket            = &apiError{"NoSuchBucket", http.StatusNotFound, "The specified bucket does not exist."}
	errMethodNotAllowed        = &apiError{"MethodNotAllowed", http.StatusMethodNotAllowed, "The specified method is not allowed against this resource."}
	errBucketAlreadyOwnedByYou = &apiError{"BucketAlreadyOwnedByYou", http.StatusConflict, "Your previous request to create the named bucket succeeded and you already own it."}
	errInternal                = &apiError{"InternalError", http.StatusInternalServerError, "We encountered an internal error. Please try again."}
	errNotImplemented          = &apiError{"NotImplemented", http.StatusNotImplemented, "A header or request you provided implies functionality that is not implemented."}
	errSlowDown                = &apiError{"SlowDown", http.StatusServiceUnavailable, "Please reduce your request rate."}
	errNoSuchKey               = &apiError{"NoSuchKey", http.StatusNotFound, "The specified key does not exist."}
	errKeyTooLong              = &apiError{"KeyTooLongError", http.StatusBadRequest, "Your key is too long."}
	errMissingContentLength    = &apiError{"MissingContentLength", http.StatusLengthRequired, "You must provide the Content-Length HTTP header."}
	errEntityTooLarge          = &apiError{"EntityTooLarge", http.StatusBadRequest, "Your proposed upload exceeds the maximum allowed object size."}
	errIncompleteBody          = &apiError{"IncompleteBody", http.StatusBadRequest, "You did not provide the number of bytes specified by the Content-Length HTTP header."}
	errInvalidDigest           = &apiError{"InvalidDigest", http.StatusBadRequest, "The Content-MD5 you specified is not valid."}
	errBadDigest               = &apiError{"BadDigest", http.StatusBadRequest, "The Content-MD5 you specified did not match what we received."}
	errMetadataTooLarge        = &apiError{"MetadataTooLarge", http.StatusBadRequest, "Your metadata headers exceed the maximum allowed metadata size."}
	errBucketNotEmpty          = &apiError{"BucketNotEmpty", http.StatusConflict, "The bucket you tried to delete is not empty."}
	errInvalidArgument         = &apiError{"InvalidArgument", http.StatusBadRequest, "Invalid Argument"}
	errMalformedXML            = &apiError{"MalformedXML", http.StatusBadRequest, "The XML you provided was not well-formed or did not validate against our published schema."}
	errNoSuchUpload            = &apiError{"NoSuchUpload", http.StatusNotFound, "The specified multipart upload does not exist. The upload ID might be invalid, or the multipart upload might have been aborted or completed."}
	errInvalidPart             = &apiError{"InvalidPart", http.StatusBadRequest, "One or more of the specified parts could not be found. The part might not have been uploaded, or the specified ETag might not match the ETag of the part."}
	errInvalidPartOrder        = &apiError{"InvalidPartOrder", http.StatusBadRequest, "The list of parts was not in ascending order. The parts list must be specified in order by part number."}
	errEntityTooSmall          = &apiError{"EntityTooSmall", http.StatusBadRequest, "Your proposed upload is smaller than the minimum allowed object size."}
	errPreconditionFailed      = &apiError{"PreconditionFailed", http.StatusPreconditionFailed, "At least one of the pre-conditions you specified did not hold."}
	errInvalidRequest          = &apiError{"InvalidRequest", http.StatusBadRequest, "This copy request is illegal because it is trying to copy an object to itself without changing the object's metadata."}
	errCopyMarker              = &apiError{"InvalidRequest", http.StatusBadRequest, "The source of a copy request may not specifically refer to a delete marker by version id."}
	errInvalidVersion          = &apiError{"InvalidArgument", http.StatusBadRequest, "Invalid version id specified"}
	errNoSuchVersion           = &apiError{"NoSuchVersion", http.StatusNotFound, "The specified version does not exist."}
	errInvalidKey              = &apiError{"InvalidArgument", http.StatusBadRequest, "A key cannot contain the character U+0000."}
)

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string
	Message   string
	RequestID string `xml:"RequestId"`
}

// toAPIError returns err as an S3 error; it logs and hides any other error.
func toAPIError(err error, log *slog.Logger) *apiError {
	if e, ok := errors.AsType[*apiError](err); ok {
		return e
	}
	log.Error("internal error", "err", err)
	return errInternal
}

// writeError sends e as S3 XML; HEAD gets the status only.
func writeError(w http.ResponseWriter, r *http.Request, requestID string, e *apiError) {
	if r.Method == http.MethodHead {
		w.WriteHeader(e.status)
		return
	}
	writeXML(w, e.status, errorBody{Code: e.code, Message: e.message, RequestID: requestID})
}
