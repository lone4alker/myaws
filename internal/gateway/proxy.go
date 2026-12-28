package gateway

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// newProxy forwards to addr without the "/{name}" prefix.
func newProxy(name, addr string, log *slog.Logger) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: addr}
	prefix := "/" + name
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = stripPrefix(pr.Out.URL.Path, prefix)
			pr.Out.URL.RawPath = stripPrefix(pr.Out.URL.RawPath, prefix)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Error("proxy request failed", "service", name, "err", err)
			http.Error(w, "service "+name+" did not answer", http.StatusBadGateway)
		},
	}
}

// stripPrefix turns "/s3/b/k" into "/b/k" and "/s3" into "/".
func stripPrefix(p, prefix string) string {
	if p == "" {
		return "" // an empty RawPath means "use Path", so keep it empty
	}
	if rest := strings.TrimPrefix(p, prefix); rest != "" {
		return rest
	}
	return "/"
}
