package s3

import (
	"encoding/xml"
	"errors"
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
	errCopyOntoItself          = &apiError{"InvalidRequest", http.StatusBadRequest, "This copy request is illegal because it is trying to copy an object to itself without changing the object's metadata."}
	errInvalidRange            = &apiError{"InvalidRange", http.StatusRequestedRangeNotSatisfiable, "The requested range is not satisfiable"}
	errCopyMarker              = &apiError{"InvalidRequest", http.StatusBadRequest, "The source of a copy request may not specifically refer to a delete marker by version id."}
	errInvalidVersion          = &apiError{"InvalidArgument", http.StatusBadRequest, "Invalid version id specified"}
	errNoSuchVersion           = &apiError{"NoSuchVersion", http.StatusNotFound, "The specified version does not exist."}
	errInvalidKey              = &apiError{"InvalidArgument", http.StatusBadRequest, "A key cannot contain a character that XML does not allow."}
)

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string
	Message   string
	RequestID string `xml:"RequestId"`
}

// writeError sends err as S3 XML, or only its status for a HEAD; it logs and hides an error that is not an S3 error.
func (s *service) writeError(w http.ResponseWriter, r *http.Request, requestID string, err error) {
	e, ok := errors.AsType[*apiError](err)
	if !ok {
		s.log.Error("internal error", "err", err)
		e = errInternal
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(e.status)
		return
	}
	writeXML(w, e.status, errorBody{Code: e.code, Message: e.message, RequestID: requestID})
}
