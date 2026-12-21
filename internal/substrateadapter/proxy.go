// The optional daemon proxy authenticates one Actor route per endpoint.
package substrateadapter

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

const targetHeader = "ate-target-actor"
const routeHeader = "X-N8n-Actor-Authorization"

type daemonProxy struct {
	origin   string
	key      []byte
	upstream *httputil.ReverseProxy
}

// The signature authorizes one Actor at this proxy. It stays valid across requests until the shared key changes.
func (p *daemonProxy) signature(target string) string {
	mac := hmac.New(sha256.New, p.key)
	mac.Write([]byte("n8n-ate-daemon-v1\x00" + p.origin + "\x00" + target))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// EnableDaemonProxy must run before the first gRPC request.
func (s *Server) EnableDaemonProxy(origin, token string, transport http.RoundTripper) (http.Handler, error) {
	endpoint, err := url.Parse(origin)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.Port() != "8443" || endpoint.User != nil || endpoint.Path != "" || strings.ContainsAny(origin, "?#") || len(token) < 32 || transport == nil {
		return nil, errors.New("expected HTTPS proxy Service origin on port 8443, shared token and router transport")
	}
	router, err := url.Parse(s.router)
	if err != nil || router.Host == endpoint.Host {
		return nil, errors.New("expected distinct router and proxy origins")
	}
	proxy := &daemonProxy{origin: origin, key: []byte(token)}
	proxy.upstream = &httputil.ReverseProxy{
		Transport: transport, FlushInterval: -1,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(router)
			req.Out.URL.RawQuery = req.In.URL.RawQuery
			// Only the proxy needs the signature. Keep it and other caller credentials out of the workspace.
			req.Out.Header = make(http.Header)
			req.Out.Trailer = nil
			req.Out.Header.Set(targetHeader, req.In.Header.Get(targetHeader))
			if contentType := req.In.Header.Get("Content-Type"); contentType != "" {
				req.Out.Header.Set("Content-Type", contentType)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "router unavailable", http.StatusBadGateway)
		},
	}
	s.proxy = proxy
	return proxy, nil
}

func (p *daemonProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Reject duplicate headers so the proxy and router cannot select different Actors.
	targets, signatures := r.Header.Values(targetHeader), r.Header.Values(routeHeader)
	if len(targets) != 1 || len(signatures) != 1 || !hmac.Equal([]byte(signatures[0]), []byte(p.signature(targets[0]))) {
		http.Error(w, "invalid daemon route", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" || r.URL.IsAbs() || !strings.HasPrefix(r.URL.Path, "/") {
		http.Error(w, "invalid daemon request", http.StatusBadRequest)
		return
	}
	p.upstream.ServeHTTP(w, r)
}
