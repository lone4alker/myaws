// Package client sends all requests to the myaws gateway; the CLI and the TUI use only this package.
package client

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

// Client sends the S3 requests of the CLI and the TUI to one gateway.
type Client struct {
	endpoint string
	hc       *http.Client
}

// New returns a client for the gateway at endpoint, such as http://127.0.0.1:9001.
func New(endpoint string, hc *http.Client) *Client {
	return &Client{endpoint: strings.TrimSuffix(endpoint, "/"), hc: hc}
}

// Endpoint is the gateway address that the client sends to.
func (c *Client) Endpoint() string { return c.endpoint }

// Error is an error reply. A HEAD reply has no body, so its Code is empty.
type Error struct {
	Status    int
	Code      string // such as NoSuchKey
	Message   string
	RequestID string
}

func (e *Error) Error() string {
	msg := cmp.Or(e.Message, http.StatusText(e.Status))
	if e.Code != "" {
		msg = e.Code + ": " + msg
	}
	return fmt.Sprintf("%s (HTTP %d, request ID %s)", msg, e.Status, e.RequestID)
}

// ErrUnreachable means that no gateway answers at the endpoint: it does not run, or the address is wrong.
var ErrUnreachable = errors.New("cannot reach the gateway")

// do takes what request returns, and returns a 2xx response; any other reply becomes an *Error.
func (c *Client) do(req *http.Request, err error) (*http.Response, error) {
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
		return nil, fmt.Errorf("%w at %s: %w", ErrUnreachable, c.endpoint, err)
	}
	if err != nil {
		return nil, err // it already names the method and the URL
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	e := &Error{Status: resp.StatusCode, RequestID: resp.Header.Get("x-amz-request-id")}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var x struct{ Code, Message string }
	if xml.Unmarshal(body, &x) == nil {
		e.Code, e.Message = x.Code, x.Message
	} else {
		e.Message = strings.TrimSpace(string(body)) // not S3 XML, such as a 502 of the gateway
	}
	if resp.Header.Get("x-amz-delete-marker") == "true" { // only the headers name the marker, and a HEAD reply has no body
		e.Message = "version " + Printable(resp.Header.Get(versionHeader)) + " is a delete marker"
	}
	return nil, fmt.Errorf("%s %s: %w", req.Method, req.URL.EscapedPath(), e)
}
