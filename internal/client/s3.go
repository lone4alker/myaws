package client

import (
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

const metaPrefix = "x-amz-meta-"

var errNoKey = errors.New("client: an object operation needs a key")

// Bucket is one bucket of ListBuckets.
type Bucket struct {
	Name    string
	Created time.Time `xml:"CreationDate"`
}

// Object is what a list or a HEAD returns. Only a HEAD fills Type and Meta.
type Object struct {
	Key          string
	Size         int64
	ETag         string // quoted, as S3 sends it
	LastModified time.Time
	Type         string            `xml:"-"`
	Meta         map[string]string `xml:"-"`
}

// PutOptions are the optional headers of a write.
type PutOptions struct {
	Type string            // Content-Type; s3d stores binary/octet-stream when it is empty
	Meta map[string]string // sent as x-amz-meta-<name>

	// The conditions fail the write with PreconditionFailed; s3d checks them when the write commits.
	IfNoneMatch bool   // If-None-Match: *: the key must not exist
	IfMatch     string // If-Match: the object must have this ETag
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

// DeleteBucket fails with BucketNotEmpty while the bucket has objects.
func (c *Client) DeleteBucket(ctx context.Context, bucket string) error {
	return c.send(c.request(ctx, http.MethodDelete, bucket, "", nil, nil))
}

// ListBuckets returns all buckets, sorted by name.
func (c *Client) ListBuckets(ctx context.Context) ([]Bucket, error) {
	var out struct {
		Buckets []Bucket `xml:"Buckets>Bucket"`
	}
	return out.Buckets, c.getXML(ctx, "", nil, &out)
}

// PutObject sends size bytes of body and returns the ETag.
func (c *Client) PutObject(ctx context.Context, bucket, key string, body io.Reader, size int64, opts PutOptions) (string, error) {
	if size == 0 {
		body = http.NoBody // else a 0 length goes as chunked, and s3d needs a Content-Length
	}
	req, err := c.objectRequest(ctx, http.MethodPut, bucket, key, nil, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	opts.set(req.Header)
	opts.setConditions(req.Header)
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return resp.Header.Get("ETag"), nil
}

// CopyObject copies srcBucket/srcKey to bucket/key; replace takes the Content-Type and Meta from opts.
func (c *Client) CopyObject(ctx context.Context, srcBucket, srcKey, bucket, key string, replace bool, opts PutOptions) (string, error) {
	req, err := c.objectRequest(ctx, http.MethodPut, bucket, key, nil, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("x-amz-copy-source", url.PathEscape(srcBucket)+"/"+url.PathEscape(srcKey))
	if replace {
		req.Header.Set("x-amz-metadata-directive", "REPLACE")
		opts.set(req.Header)
	}
	opts.setConditions(req.Header)
	var out struct{ ETag string }
	err = c.sendXML(req, nil, &out)
	return out.ETag, err
}

// GetObject returns the bytes of the object. rng is a Range header such as "bytes=0-99", or "".
func (c *Client) GetObject(ctx context.Context, bucket, key, rng string) (io.ReadCloser, error) {
	req, err := c.objectRequest(ctx, http.MethodGet, bucket, key, nil, nil)
	if err != nil {
		return nil, err
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// HeadObject returns the size, ETag, type and metadata of an object, without its bytes.
func (c *Client) HeadObject(ctx context.Context, bucket, key string) (Object, error) {
	req, err := c.objectRequest(ctx, http.MethodHead, bucket, key, nil, nil)
	if err != nil {
		return Object{}, err
	}
	resp, err := c.do(req)
	if err != nil {
		return Object{}, err
	}
	resp.Body.Close()
	h := resp.Header
	o := Object{Key: key, Size: resp.ContentLength, ETag: h.Get("ETag"), Type: h.Get("Content-Type"), Meta: map[string]string{}}
	o.LastModified, _ = http.ParseTime(h.Get("Last-Modified"))
	for name, vs := range h {
		if n, ok := strings.CutPrefix(strings.ToLower(name), metaPrefix); ok {
			o.Meta[n] = strings.Join(vs, ",")
		}
	}
	return o, nil
}

// DeleteObject succeeds also for a key that does not exist, as in S3.
func (c *Client) DeleteObject(ctx context.Context, bucket, key string) error {
	return c.send(c.objectRequest(ctx, http.MethodDelete, bucket, key, nil, nil))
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
	return page, c.getXML(ctx, bucket, q, &page)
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
	return c.sendXML(req, err, v)
}

// sendXML sends a request and decodes its XML reply into v.
func (c *Client) sendXML(req *http.Request, err error, v any) error {
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return xml.NewDecoder(resp.Body).Decode(v)
}
