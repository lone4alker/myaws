package gateway

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// newProxy forwards to addr with the path unchanged.
func newProxy(name, addr string, log *slog.Logger) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: addr}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Close = true // the service stops after each request, so a kept-alive connection is dead
		},
		ModifyResponse: func(resp *http.Response) error {
			log.Info("service answered", "status", resp.StatusCode)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Error("proxy request failed", "err", err)
			http.Error(w, "service "+name+" did not answer", http.StatusBadGateway)
		},
	}
}
