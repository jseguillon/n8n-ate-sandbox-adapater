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
	"strconv"
	"strings"
	"time"
)

const targetHeader = "ate-target-actor"
const routeHeader = "X-N8n-Actor-Authorization"

type daemonProxy struct {
	origin   string
	key      []byte
	upstream *httputil.ReverseProxy
	ttl      time.Duration
}

const DefaultSignatureTTL = 15 * time.Minute

// The runner reuses the signed route until it obtains a fresh endpoint.
func (p *daemonProxy) signature(target string) string {
	expires := strconv.FormatInt(time.Now().Add(p.ttl).Unix(), 10)
	return expires + "." + p.sign(target, expires)
}

func (p *daemonProxy) sign(target, expires string) string {
	mac := hmac.New(sha256.New, p.key)
	mac.Write([]byte("n8n-ate-daemon-v2\x00" + p.origin + "\x00" + target + "\x00" + expires))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (p *daemonProxy) valid(target, value string) bool {
	expires, signature, found := strings.Cut(value, ".")
	deadline, err := strconv.ParseInt(expires, 10, 64)
	now := time.Now()
	return found && err == nil && deadline > now.Unix() && deadline <= now.Add(p.ttl).Unix() &&
		hmac.Equal([]byte(signature), []byte(p.sign(target, expires)))
}

// EnableDaemonProxy must run before the first gRPC request.
func (s *Server) EnableDaemonProxy(origin, signingKey string, ttl time.Duration, transport http.RoundTripper) (http.Handler, error) {
	endpoint, err := url.Parse(origin)
	if err != nil {
		return nil, errors.New("invalid daemon proxy origin")
	}
	validPort := endpoint.Scheme == "https" && endpoint.Port() == "8443" || endpoint.Scheme == "http" && endpoint.Port() == "8080"
	if endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Path != "" || strings.ContainsAny(origin, "?#") || !validPort {
		return nil, errors.New("expected proxy Service origin with https on 8443 or http on 8080")
	}
	if len(signingKey) < 32 || ttl < time.Second || ttl%time.Second != 0 || transport == nil {
		return nil, errors.New("expected HMAC key, a positive whole-second signature TTL and router transport")
	}
	router, err := url.Parse(s.router)
	if err != nil || router.Host == endpoint.Host {
		return nil, errors.New("expected distinct router and proxy origins")
	}
	proxy := &daemonProxy{origin: origin, key: []byte(signingKey), ttl: ttl}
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
	if len(targets) != 1 || len(signatures) != 1 || !p.valid(targets[0], signatures[0]) {
		http.Error(w, "invalid daemon route", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" || r.URL.IsAbs() || !strings.HasPrefix(r.URL.Path, "/") {
		http.Error(w, "invalid daemon request", http.StatusBadRequest)
		return
	}
	p.upstream.ServeHTTP(w, r)
}
