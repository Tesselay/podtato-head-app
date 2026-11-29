package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "s3cret"

// newTestApp wires the injector the way main.go does: the middleware in
// front of the routes, plus the control endpoint.
func newTestApp() http.Handler {
	f := NewFaultInjector(testToken)
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	routes := http.NewServeMux()
	routes.HandleFunc("/healthz", HealthHandler)
	routes.HandleFunc("/readyz", ok)
	routes.HandleFunc("/metrics", ok)
	routes.HandleFunc("/", ok)
	routes.Handle("/admin/fault", f)
	return f.Middleware(routes)
}

// call sends one request and returns the status code and body.
func call(t *testing.T, app http.Handler, method, url, token string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, url, nil)
	if token != "" {
		req.Header.Set("X-Fault-Token", token)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestNoFaultByDefault(t *testing.T) {
	app := newTestApp()
	for _, path := range []string{"/healthz", "/readyz", "/", "/assets/podtato.css"} {
		if code, _ := call(t, app, http.MethodGet, path, ""); code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, code)
		}
	}
}

func TestScopes(t *testing.T) {
	paths := []string{"/healthz", "/readyz", "/", "/assets/podtato.css", "/metrics", "/admin/fault"}
	want := map[string][]int{
		//        /healthz /readyz /    /assets /metrics /admin/fault
		"health": {503, 503, 200, 200, 200, 200},
		"app":    {200, 200, 503, 503, 200, 200},
		"all":    {503, 503, 503, 503, 200, 200},
	}
	for scope, codes := range want {
		t.Run(scope, func(t *testing.T) {
			app := newTestApp()
			if code, body := call(t, app, http.MethodPost, "/admin/fault?scope="+scope, testToken); code != http.StatusOK {
				t.Fatalf("POST scope=%s = %d %q", scope, code, body)
			}
			for i, path := range paths {
				// The token is sent everywhere; only /admin/fault looks at it.
				if code, _ := call(t, app, http.MethodGet, path, testToken); code != codes[i] {
					t.Errorf("GET %s = %d, want %d", path, code, codes[i])
				}
			}
		})
	}
}

func TestDeleteEndsTheFault(t *testing.T) {
	app := newTestApp()
	call(t, app, http.MethodPost, "/admin/fault?scope=all", testToken)
	if code, body := call(t, app, http.MethodDelete, "/admin/fault", testToken); code != http.StatusOK || !strings.HasPrefix(body, "fault=none ") {
		t.Fatalf("DELETE = %d %q", code, body)
	}
	if code, _ := call(t, app, http.MethodGet, "/healthz", ""); code != http.StatusOK {
		t.Errorf("GET /healthz after DELETE = %d, want 200", code)
	}
}

func TestFaultEndsByItself(t *testing.T) {
	app := newTestApp()
	call(t, app, http.MethodPost, "/admin/fault?scope=health&for=100ms", testToken)
	if code, _ := call(t, app, http.MethodGet, "/healthz", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("GET /healthz during the fault = %d, want 503", code)
	}
	time.Sleep(150 * time.Millisecond)
	if code, _ := call(t, app, http.MethodGet, "/healthz", ""); code != http.StatusOK {
		t.Errorf("GET /healthz after the fault expired = %d, want 200", code)
	}
}

func TestControlEndpointNeedsTheToken(t *testing.T) {
	app := newTestApp()
	for _, token := range []string{"", "wrong", "s3cre", "s3cret2"} {
		if code, _ := call(t, app, http.MethodPost, "/admin/fault?scope=all", token); code != http.StatusForbidden {
			t.Errorf("token %q: status %d, want 403", token, code)
		}
	}
	if code, _ := call(t, app, http.MethodGet, "/healthz", ""); code != http.StatusOK {
		t.Errorf("a rejected call changed the state: /healthz = %d", code)
	}
}

func TestEmptyTokenNeverAuthorizes(t *testing.T) {
	f := NewFaultInjector("") // main.go never does this, but it must stay safe
	if code, _ := call(t, f, http.MethodPost, "/admin/fault?scope=all", ""); code != http.StatusForbidden {
		t.Errorf("status %d, want 403", code)
	}
}

func TestBadRequests(t *testing.T) {
	app := newTestApp()
	cases := []struct {
		method, url string
		want        int
	}{
		{http.MethodPost, "/admin/fault", http.StatusBadRequest},                    // no scope
		{http.MethodPost, "/admin/fault?scope=everything", http.StatusBadRequest},   // unknown scope
		{http.MethodPost, "/admin/fault?scope=all&for=soon", http.StatusBadRequest}, // not a duration
		{http.MethodPost, "/admin/fault?scope=all&for=-5m", http.StatusBadRequest},  // negative
		{http.MethodPut, "/admin/fault?scope=all", http.StatusMethodNotAllowed},     // wrong method
	}
	for _, c := range cases {
		if code, _ := call(t, app, c.method, c.url, testToken); code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.url, code, c.want)
		}
	}
	if code, _ := call(t, app, http.MethodGet, "/", ""); code != http.StatusOK {
		t.Errorf("a bad request changed the state: / = %d", code)
	}
}

// Over a real connection the status line names the address the request
// arrived on. Behind the ALB, that is the target you just broke.
func TestStatusLineNamesTheTarget(t *testing.T) {
	srv := httptest.NewServer(newTestApp())
	defer srv.Close()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/admin/fault?scope=health&for=1m", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Fault-Token", testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	line := string(body) // e.g. "fault=health ends=2026-11-28T14:05:00Z target=127.0.0.1:41234 host=..."
	if !strings.HasPrefix(line, "fault=health ends=20") || !strings.Contains(line, " target=127.0.0.1:") {
		t.Errorf("status line = %q", line)
	}
}

// Requests run in parallel. With `go test -race` this fails if the state is
// read or written without holding the lock.
func TestConcurrentUse(t *testing.T) {
	app := newTestApp()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); call(t, app, http.MethodGet, "/healthz", "") }()
		go func() { defer wg.Done(); call(t, app, http.MethodPost, "/admin/fault?scope=health&for=1s", testToken) }()
	}
	wg.Wait()
}