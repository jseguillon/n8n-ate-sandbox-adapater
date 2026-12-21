package substrateadapter

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDaemonProxy(t *testing.T) {
	for _, origin := range []string{"https://adapter.sandbox-system.svc:8443", "http://adapter.sandbox-system.svc:8080"} {
		t.Run(origin, func(t *testing.T) { checkDaemonProxy(t, origin) })
	}
}

func checkDaemonProxy(t *testing.T, origin string) {
	t.Helper()
	signingKey := strings.Repeat("a", 32)
	calls := make(chan string, 2)
	// Stand in for the ATE router and inspect what crosses the proxy boundary.
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "attacker.invalid" {
			t.Error("forwarded client host")
		}
		if r.Header.Get(routeHeader) != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("leaked credential or client metadata")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "example" || r.Method != "PUT" || r.Header.Get("Content-Type") != "application/octet-stream" || r.RequestURI != "/files?path=%2Fa%26b" {
			t.Error("changed file request")
		}
		calls <- r.Header.Get(targetHeader)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("saved"))
	}))
	defer upstream.Close()
	adapter, err := New(nil, "space", "template", "runner", upstream.URL, 2)
	if err != nil {
		t.Fatal(err)
	}
	transport := upstream.Client().Transport
	for _, bad := range []string{"http://proxy:8443", "https://user@proxy:8443", "https://proxy:8443/x", "https://proxy:9443", "https://proxy:8443?q"} {
		if _, err := adapter.EnableDaemonProxy(bad, signingKey, DefaultSignatureTTL, transport); err == nil {
			t.Fatal("accepted invalid proxy origin")
		}
	}
	proxy, err := adapter.EnableDaemonProxy(origin, signingKey, DefaultSignatureTTL, transport)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := adapter.ref("f11d5c09-c059-4471-97b2-d8dc22c29861")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := adapter.endpoint(ref)
	if endpoint.BaseUrl != origin || endpoint.Headers[routeHeader] == "" || endpoint.Headers[routeHeader] == signingKey {
		t.Fatal("invalid daemon endpoint")
	}
	// Replay the endpoint headers as the runner does, then add credentials that must stay local.
	request := func() *http.Request {
		r := httptest.NewRequest("PUT", "/files?path=%2Fa%26b", strings.NewReader("example"))
		r.Host = "attacker.invalid"
		for name, value := range endpoint.Headers {
			r.Header.Set(name, value)
		}
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Authorization", "private")
		r.Header.Set("X-Api-Key", "private")
		r.Header.Set("X-Forwarded-For", "private")
		return r
	}
	// Tamper with one header at a time. Every rejection must happen before the router sees a request.
	bearer := strings.Repeat("b", 64)
	runner := daemonProxy{origin: origin, key: []byte(bearer), ttl: DefaultSignatureTTL}
	for _, modify := range []func(http.Header){
		func(h http.Header) { h.Set(routeHeader, runner.signature(h.Get(targetHeader))) },
		func(h http.Header) { h.Del(routeHeader) },
		func(h http.Header) { h.Add(routeHeader, "duplicate") },
		func(h http.Header) { h.Set(targetHeader, "space/web-"+ref.Name) },
		func(h http.Header) { h.Add(targetHeader, "other/actor") },
		func(h http.Header) { h.Set(routeHeader, signingKey) },
	} {
		r := request()
		modify(r.Header)
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("expected 403, got %d", w.Code)
		}
	}
	if len(calls) != 0 {
		t.Fatal("router called before verification")
	}
	// The original signed route must still deliver the file and return the upstream response.
	w := httptest.NewRecorder()
	proxy.ServeHTTP(w, request())
	if w.Code != 201 || w.Body.String() != "saved" || len(calls) != 1 || <-calls != "space/"+ref.Name {
		t.Fatal("proxy did not preserve the route or response")
	}
}

func TestSignatureLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if DefaultSignatureTTL != 15*time.Minute {
			t.Fatal("unexpected default TTL")
		}
		const target = "space/actor"
		for _, ttl := range []time.Duration{DefaultSignatureTTL, 30 * time.Second} {
			proxy := daemonProxy{origin: "http://adapter:8080", key: []byte(strings.Repeat("x", 32)), ttl: ttl}
			value := proxy.signature(target)
			_, mac, _ := strings.Cut(value, ".")
			if !proxy.valid(target, value) || proxy.valid("space/another", value) || proxy.valid(target, "invalid") || proxy.valid(target, mac) {
				t.Fatal("invalid binding")
			}
			time.Sleep(ttl - time.Second)
			if !proxy.valid(target, value) {
				t.Fatal("expired too early")
			}
			time.Sleep(time.Second)
			if proxy.valid(target, value) {
				t.Fatal("accepted at expiry")
			}
			request := httptest.NewRequest("GET", "/healthz", nil)
			request.Header.Set(targetHeader, target)
			request.Header.Set(routeHeader, value)
			response := httptest.NewRecorder()
			proxy.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatal("expired request reached the router")
			}
			next := proxy.signature(target)
			expiry, _, _ := strings.Cut(next, ".")
			if !proxy.valid(target, next) || proxy.valid(target, expiry+"."+mac) {
				t.Fatal("expiry must be signed")
			}
		}
	})
}

func TestHTTPRequiresSignature(t *testing.T) {
	adapter, err := New(nil, "space", "template", "runner", "https://router:443", 2)
	if err != nil {
		t.Fatal(err)
	}
	signingKey := strings.Repeat("a", 32)
	for _, ttl := range []time.Duration{0, -time.Minute, 100 * time.Millisecond} {
		if _, err := adapter.EnableDaemonProxy("http://adapter:8080", signingKey, ttl, http.DefaultTransport); err == nil {
			t.Fatal("invalid signature TTL accepted")
		}
	}
	handler, err := adapter.EnableDaemonProxy("http://adapter:8080", signingKey, DefaultSignatureTTL, http.DefaultTransport)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/healthz", nil)
	r.Header.Set(targetHeader, "space/actor")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatal("unsigned HTTP request accepted")
	}
}
