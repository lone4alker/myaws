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

const (
	PartSize = 8 << 20 // the part size of Upload, as in the AWS CLI; s3d needs 5 MiB or more in each part but the last
	maxParts = 10000   // in one upload
)

// partSize is PartSize, or more when size needs more than maxParts parts.
func partSize(size int64) int64 { return max(PartSize, (size+maxParts-1)/maxParts) }

type part struct {
	PartNumber int
	ETag       string
}

// Upload sends body as one PutObject up to PartSize, else in parts, because one PUT takes 5 GiB at most.
func (c *Client) Upload(ctx context.Context, bucket, key string, body io.Reader, size int64, opts PutOptions) (Written, error) {
	if size <= PartSize {
		return c.PutObject(ctx, bucket, key, body, size, opts)
	}
	id, err := c.createUpload(ctx, bucket, key, opts)
	if err != nil {
		return Written{}, err
	}
	w, err := c.sendParts(ctx, bucket, key, id, body, size, opts)
	if err != nil {
		// The abort frees the parts in s3d. WithoutCancel: after a Ctrl-C, it must still go out.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return Written{}, errors.Join(err, c.abortUpload(actx, bucket, key, id))
	}
	return w, nil
}

func (c *Client) sendParts(ctx context.Context, bucket, key, id string, body io.Reader, size int64, opts PutOptions) (Written, error) {
	var parts []part
	ps := partSize(size)
	for n, off := 1, int64(0); off < size; n, off = n+1, off+ps {
		etag, err := c.uploadPart(ctx, bucket, key, id, n, io.LimitReader(body, ps), min(ps, size-off))
		if err != nil {
			return Written{}, err
		}
		parts = append(parts, part{n, etag})
	}
	return c.completeUpload(ctx, bucket, key, id, parts, opts)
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
	_, err = c.sendXML(req, nil, &out)
	return out.UploadID, err
}

func (c *Client) uploadPart(ctx context.Context, bucket, key, id string, n int, body io.Reader, size int64) (string, error) {
	q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {id}}
	req, err := c.objectRequest(ctx, http.MethodPut, bucket, key, q, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	resp, err := c.do(req, nil)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return resp.Header.Get("ETag"), nil
}

// completeUpload sends the conditions of opts: s3d checks them at Complete, not at Create.
func (c *Client) completeUpload(ctx context.Context, bucket, key, id string, parts []part, opts PutOptions) (Written, error) {
	body, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}{Parts: parts})
	if err != nil {
		return Written{}, err
	}
	req, err := c.objectRequest(ctx, http.MethodPost, bucket, key, url.Values{"uploadId": {id}}, bytes.NewReader(body))
	if err != nil {
		return Written{}, err
	}
	opts.setConditions(req.Header)
	var out struct{ ETag string }
	h, err := c.sendXML(req, nil, &out)
	return Written{out.ETag, h.Get(versionHeader)}, err
}

func (c *Client) abortUpload(ctx context.Context, bucket, key, id string) error {
	return c.send(c.objectRequest(ctx, http.MethodDelete, bucket, key, url.Values{"uploadId": {id}}, nil))
}
