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
	"time"
)

// PartSize is the part size of a multipart upload, as in the AWS CLI.
// s3d needs 5 MiB at least in each part but the last.
const PartSize = 8 << 20

type part struct {
	PartNumber int
	ETag       string
}

// Upload sends size bytes of body and returns the ETag: one PutObject up to PartSize, and a
// multipart upload above it, because one PUT takes 5 GiB at most. The CLI and the TUI use it.
func (c *Client) Upload(ctx context.Context, bucket, key string, body io.Reader, size int64, opts PutOptions) (string, error) {
	if size <= PartSize {
		return c.PutObject(ctx, bucket, key, body, size, opts)
	}
	return c.putInParts(ctx, bucket, key, body, size, opts)
}

// putInParts sends body as a multipart upload of PartSize parts. If a step fails,
// it aborts the upload, so s3d frees the parts.
func (c *Client) putInParts(ctx context.Context, bucket, key string, body io.Reader, size int64, opts PutOptions) (string, error) {
	id, err := c.createUpload(ctx, bucket, key, opts)
	if err != nil {
		return "", err
	}
	etag, err := c.sendParts(ctx, bucket, key, id, body, size)
	if err != nil {
		// WithoutCancel: after a Ctrl-C, the abort must still go out.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return "", errors.Join(err, c.abortUpload(actx, bucket, key, id))
	}
	return etag, nil
}

func (c *Client) sendParts(ctx context.Context, bucket, key, id string, body io.Reader, size int64) (string, error) {
	var parts []part
	for n, off := 1, int64(0); off < size; n, off = n+1, off+PartSize {
		etag, err := c.uploadPart(ctx, bucket, key, id, n, io.LimitReader(body, PartSize), min(PartSize, size-off))
		if err != nil {
			return "", err
		}
		parts = append(parts, part{n, etag})
	}
	return c.completeUpload(ctx, bucket, key, id, parts)
}

func (c *Client) createUpload(ctx context.Context, bucket, key string, opts PutOptions) (string, error) {
	req, err := c.objectRequest(ctx, http.MethodPost, bucket, key, url.Values{"uploads": {""}}, nil)
	if err != nil {
		return "", err
	}
	opts.set(req.Header)
	var out struct {
		UploadID string `xml:"UploadId"`
	}
	err = c.sendXML(req, nil, &out)
	return out.UploadID, err
}

func (c *Client) uploadPart(ctx context.Context, bucket, key, id string, n int, body io.Reader, size int64) (string, error) {
	q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {id}}
	req, err := c.objectRequest(ctx, http.MethodPut, bucket, key, q, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return resp.Header.Get("ETag"), nil
}

func (c *Client) completeUpload(ctx context.Context, bucket, key, id string, parts []part) (string, error) {
	body, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}{Parts: parts})
	if err != nil {
		return "", err
	}
	req, err := c.objectRequest(ctx, http.MethodPost, bucket, key, url.Values{"uploadId": {id}}, bytes.NewReader(body))
	var out struct{ ETag string }
	err = c.sendXML(req, err, &out)
	return out.ETag, err
}

func (c *Client) abortUpload(ctx context.Context, bucket, key, id string) error {
	return c.send(c.objectRequest(ctx, http.MethodDelete, bucket, key, url.Values{"uploadId": {id}}, nil))
}
