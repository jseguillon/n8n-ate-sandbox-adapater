package substrateadapter

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDaemonProxy(t *testing.T) {
	const origin = "https://adapter.sandbox-system.svc:8443"
	token := strings.Repeat("a", 32)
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
		if _, err := adapter.EnableDaemonProxy(bad, token, transport); err == nil {
			t.Fatal("accepted invalid proxy origin")
		}
	}
	proxy, err := adapter.EnableDaemonProxy(origin, token, transport)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := adapter.ref("f11d5c09-c059-4471-97b2-d8dc22c29861")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := adapter.endpoint(ref)
	if endpoint.BaseUrl != origin || endpoint.Headers[routeHeader] == "" || endpoint.Headers[routeHeader] == token {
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
	for _, modify := range []func(http.Header){
		func(h http.Header) { h.Del(routeHeader) },
		func(h http.Header) { h.Add(routeHeader, "duplicate") },
		func(h http.Header) { h.Set(targetHeader, "space/web-"+ref.Name) },
		func(h http.Header) { h.Add(targetHeader, "other/actor") },
		func(h http.Header) { h.Set(routeHeader, token) },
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
