package client

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	metaPrefix    = "x-amz-meta-"
	versionHeader = "x-amz-version-id"
)

// The versioning states of PutBucketVersioning; GetBucketVersioning also returns "" for a bucket that never had versioning.
const (
	VersioningEnabled   = "Enabled"
	VersioningSuspended = "Suspended"
)

var errNoKey = errors.New("client: an object operation needs a key")

// Bucket is one bucket of ListBuckets.
type Bucket struct {
	Name    string
	Created time.Time `xml:"CreationDate"`
}

// Object is what a list or a HEAD returns. Only a HEAD fills Type, Meta and VersionID.
type Object struct {
	Key          string
	Size         int64
	ETag         string // quoted, as S3 sends it
	LastModified time.Time
	Type         string            `xml:"-"`
	Meta         map[string]string `xml:"-"`
	VersionID    string            `xml:"-"` // empty when the bucket never had versioning
}

// Version is one entry of ListObjectVersions: a version of an object, or a delete marker.
type Version struct {
	XMLName      xml.Name // Version or DeleteMarker
	Key          string
	VersionID    string `xml:"VersionId"`
	Latest       bool   `xml:"IsLatest"`
	DeleteMarker bool   `xml:"-"`
	Size         int64
	ETag         string
	LastModified time.Time
}

// VersionsInput selects the entries of one ListObjectVersions page.
type VersionsInput struct {
	Prefix, Delimiter string
	KeyMarker         string // NextKeyMarker of the page before
	VersionIDMarker   string // NextVersionIDMarker of the page before
	MaxKeys           int    // 0 means the s3d default, 1000
}

// VersionsPage is one page of ListObjectVersions, newest version first for each key.
type VersionsPage struct {
	Versions            []Version
	Prefixes            []string
	Truncated           bool
	NextKeyMarker       string
	NextVersionIDMarker string
}

// Written is the reply to a PutObject, a multipart upload or a CopyObject.
type Written struct {
	ETag      string
	VersionID string // the new version; empty when the bucket never had versioning
}

// Deleted is the reply to a DeleteObject.
type Deleted struct {
	VersionID    string // the new delete marker, or the version that went
	DeleteMarker bool   // a delete marker was added, or the version that went was one
}

// GetOptions select what a GetObject returns.
type GetOptions struct {
	VersionID string // empty is the latest version
	Range     string // a Range header such as "bytes=0-99", or empty
}

// PutOptions are the optional headers of a write.
type PutOptions struct {
	Type string            // Content-Type; s3d stores binary/octet-stream when it is empty
	Meta map[string]string // sent as x-amz-meta-<name>

	// The conditions fail the write with PreconditionFailed; s3d checks them when the write commits.
	IfNoneMatch bool   // If-None-Match: *: the key must not exist
	IfMatch     string // If-Match: the object must have this ETag

	SourceVersion string // CopyObject copies this version of the source, not the latest one
}

func (o PutOptions) set(h http.Header) {
	if o.Type != "" {
		h.Set("Content-Type", o.Type)
	}
	for name, v := range o.Meta {
		h.Set(metaPrefix+name, v)
	}
}

func (o PutOptions) setConditions(h http.Header) {
	if o.IfNoneMatch {
		h.Set("If-None-Match", "*")
	}
	if o.IfMatch != "" {
		h.Set("If-Match", o.IfMatch)
	}
}

// ListInput selects the keys of one ListObjects page.
type ListInput struct {
	Prefix, Delimiter, StartAfter string
	Token                         string // NextToken of the page before
	MaxKeys                       int    // 0 means the s3d default, 1000
}

// ListPage is one page of ListObjects.
type ListPage struct {
	Objects   []Object `xml:"Contents"`
	Prefixes  []string `xml:"CommonPrefixes>Prefix"`
	NextToken string   `xml:"NextContinuationToken"` // empty on the last page
}

// CreateBucket creates a bucket; a PUT into a bucket that does not exist fails.
func (c *Client) CreateBucket(ctx context.Context, bucket string) error {
	return c.send(c.request(ctx, http.MethodPut, bucket, "", nil, nil))
}

// HeadBucket returns nil if the bucket exists.
func (c *Client) HeadBucket(ctx context.Context, bucket string) error {
	return c.send(c.request(ctx, http.MethodHead, bucket, "", nil, nil))
}

// DeleteBucket fails with BucketNotEmpty while the bucket has objects, old versions or delete markers.
func (c *Client) DeleteBucket(ctx context.Context, bucket string) error {
	return c.send(c.request(ctx, http.MethodDelete, bucket, "", nil, nil))
}

// ListBuckets returns all buckets, sorted by name.
func (c *Client) ListBuckets(ctx context.Context) ([]Bucket, error) {
	var out struct {
		Buckets []Bucket `xml:"Buckets>Bucket"`
	}
	err := c.getXML(ctx, "", nil, &out) // a separate line: Go does not say if a return reads out before or after the call
	return out.Buckets, err
}

// PutObject sends size bytes of body.
func (c *Client) PutObject(ctx context.Context, bucket, key string, body io.Reader, size int64, opts PutOptions) (Written, error) {
	if size == 0 {
		body = http.NoBody // else a 0 length goes as chunked, and s3d needs a Content-Length
	}
	req, err := c.objectRequest(ctx, http.MethodPut, bucket, key, nil, body)
	if err != nil {
		return Written{}, err
	}
	req.ContentLength = size
	opts.set(req.Header)
	opts.setConditions(req.Header)
	resp, err := c.do(req)
	if err != nil {
		return Written{}, err
	}
	resp.Body.Close()
	return Written{resp.Header.Get("ETag"), resp.Header.Get(versionHeader)}, nil
}

// CopyObject copies srcBucket/srcKey to bucket/key; replace takes the Content-Type and Meta from opts.
func (c *Client) CopyObject(ctx context.Context, srcBucket, srcKey, bucket, key string, replace bool, opts PutOptions) (Written, error) {
	req, err := c.objectRequest(ctx, http.MethodPut, bucket, key, nil, nil)
	if err != nil {
		return Written{}, err
	}
	src := url.PathEscape(srcBucket) + "/" + url.PathEscape(srcKey)
	if opts.SourceVersion != "" {
		src += "?versionId=" + url.QueryEscape(opts.SourceVersion)
	}
	req.Header.Set("x-amz-copy-source", src)
	if replace {
		req.Header.Set("x-amz-metadata-directive", "REPLACE")
		opts.set(req.Header)
	}
	opts.setConditions(req.Header)
	var out struct{ ETag string }
	h, err := c.sendXML(req, nil, &out)
	return Written{out.ETag, h.Get(versionHeader)}, err
}

// GetObject returns the bytes of the object.
func (c *Client) GetObject(ctx context.Context, bucket, key string, opts GetOptions) (io.ReadCloser, error) {
	req, err := c.objectRequest(ctx, http.MethodGet, bucket, key, versionQuery(opts.VersionID), nil)
	if err != nil {
		return nil, err
	}
	if opts.Range != "" {
		req.Header.Set("Range", opts.Range)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// HeadObject returns the size, ETag, type and metadata of an object, without its bytes; version "" is the latest.
func (c *Client) HeadObject(ctx context.Context, bucket, key, version string) (Object, error) {
	req, err := c.objectRequest(ctx, http.MethodHead, bucket, key, versionQuery(version), nil)
	if err != nil {
		return Object{}, err
	}
	resp, err := c.do(req)
	if err != nil {
		return Object{}, err
	}
	resp.Body.Close()
	h := resp.Header
	o := Object{Key: key, Size: resp.ContentLength, ETag: h.Get("ETag"), Type: h.Get("Content-Type"), Meta: map[string]string{},
		VersionID: h.Get(versionHeader)}
	o.LastModified, _ = http.ParseTime(h.Get("Last-Modified"))
	for name, vs := range h {
		if n, ok := strings.CutPrefix(strings.ToLower(name), metaPrefix); ok {
			o.Meta[n] = strings.Join(vs, ",")
		}
	}
	return o, nil
}

// DeleteObject succeeds also for a key that does not exist, as in S3. With versioning, version "" adds a
// delete marker, and a version ID removes that version for good.
func (c *Client) DeleteObject(ctx context.Context, bucket, key, version string) (Deleted, error) {
	req, err := c.objectRequest(ctx, http.MethodDelete, bucket, key, versionQuery(version), nil)
	if err != nil {
		return Deleted{}, err
	}
	resp, err := c.do(req)
	if err != nil {
		return Deleted{}, err
	}
	resp.Body.Close()
	return Deleted{VersionID: resp.Header.Get(versionHeader), DeleteMarker: resp.Header.Get("x-amz-delete-marker") == "true"}, nil
}

// GetBucketVersioning returns Enabled, Suspended, or "" for a bucket that never had versioning.
func (c *Client) GetBucketVersioning(ctx context.Context, bucket string) (string, error) {
	var out struct{ Status string }
	err := c.getXML(ctx, bucket, url.Values{"versioning": {""}}, &out)
	return out.Status, err
}

// PutBucketVersioning sets status, Enabled or Suspended; a bucket never goes back to no versioning.
func (c *Client) PutBucketVersioning(ctx context.Context, bucket, status string) error {
	body, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"VersioningConfiguration"`
		Status  string
	}{Status: status})
	if err != nil {
		return err
	}
	return c.send(c.request(ctx, http.MethodPut, bucket, "", url.Values{"versioning": {""}}, bytes.NewReader(body)))
}

// ListObjectVersions returns one page of ListObjectVersions.
func (c *Client) ListObjectVersions(ctx context.Context, bucket string, in VersionsInput) (VersionsPage, error) {
	q := url.Values{"versions": {""}}
	for k, v := range map[string]string{"prefix": in.Prefix, "delimiter": in.Delimiter,
		"key-marker": in.KeyMarker, "version-id-marker": in.VersionIDMarker} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if in.MaxKeys > 0 {
		q.Set("max-keys", strconv.Itoa(in.MaxKeys))
	}
	var out struct {
		Entries             []Version `xml:",any"` // the Version and DeleteMarker elements, in list order
		Prefixes            []string  `xml:"CommonPrefixes>Prefix"`
		Truncated           bool      `xml:"IsTruncated"`
		NextKeyMarker       string
		NextVersionIDMarker string `xml:"NextVersionIdMarker"`
	}
	if err := c.getXML(ctx, bucket, q, &out); err != nil {
		return VersionsPage{}, err
	}
	page := VersionsPage{Prefixes: out.Prefixes, Truncated: out.Truncated,
		NextKeyMarker: out.NextKeyMarker, NextVersionIDMarker: out.NextVersionIDMarker}
	for _, v := range out.Entries {
		switch v.XMLName.Local {
		case "DeleteMarker":
			v.DeleteMarker = true
		case "Version":
		default:
			continue // ",any" also gets Name, Prefix and the other fields of the page
		}
		page.Versions = append(page.Versions, v)
	}
	return page, nil
}

// versionQuery is the ?versionId= of a request for one version; nil asks for the latest one.
func versionQuery(version string) url.Values {
	if version == "" {
		return nil
	}
	return url.Values{"versionId": {version}}
}

// ListObjects returns one page of ListObjectsV2.
func (c *Client) ListObjects(ctx context.Context, bucket string, in ListInput) (ListPage, error) {
	q := url.Values{"list-type": {"2"}}
	for k, v := range map[string]string{"prefix": in.Prefix, "delimiter": in.Delimiter,
		"start-after": in.StartAfter, "continuation-token": in.Token} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if in.MaxKeys > 0 {
		q.Set("max-keys", strconv.Itoa(in.MaxKeys))
	}
	var page ListPage
	err := c.getXML(ctx, bucket, q, &page)
	return page, err
}

// request builds the URL /bucket/key; PathEscape also escapes "/", so no proxy cleans a key such as "a//b".
func (c *Client) request(ctx context.Context, method, bucket, key string, q url.Values, body io.Reader) (*http.Request, error) {
	u := c.endpoint + "/" + url.PathEscape(bucket)
	if key != "" {
		u += "/" + url.PathEscape(key)
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return http.NewRequestWithContext(ctx, method, u, body)
}

// objectRequest refuses an empty key: "DELETE /bucket/" would delete the bucket.
func (c *Client) objectRequest(ctx context.Context, method, bucket, key string, q url.Values, body io.Reader) (*http.Request, error) {
	if key == "" {
		return nil, errNoKey
	}
	return c.request(ctx, method, bucket, key, q, body)
}

// send sends a request whose reply has no data that the caller needs.
func (c *Client) send(req *http.Request, err error) error {
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *Client) getXML(ctx context.Context, bucket string, q url.Values, v any) error {
	req, err := c.request(ctx, http.MethodGet, bucket, "", q, nil)
	_, err = c.sendXML(req, err, v)
	return err
}

// sendXML sends a request, decodes its XML reply into v, and returns the reply headers; nil on an error.
func (c *Client) sendXML(req *http.Request, err error, v any) (http.Header, error) {
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return resp.Header, xml.NewDecoder(resp.Body).Decode(v)
}
