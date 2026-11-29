package handlers

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// FaultInjector allows breaking the app on purpose while it runs, reactions of the infrastructure
// can be tested accordingly It has two parts:
//
//   - Middleware wraps every route. While a fault is active it answers
//     503 Service Unavailable itself, the real handler never runs.
//   - ServeHTTP is the control endpoint, /admin/fault, that switches a
//     fault on and off.
//
// The scope of a fault decides which requests fail:
//
//	health  /healthz and /readyz fail; users are still served
//	app     everything else fails; health checks keep passing
//	all     everything fails
//
// /admin/fault and /metrics never fail.
type FaultInjector struct {
	token string // callers must send it in the X-Fault-Token header

	// Go serves every request in its own goroutine, so many requests read
	// scope and until at the same moment. The mutex lets only one goroutine
	// at a time touch them, which keeps the pair consistent.
	mu    sync.Mutex
	scope string    // "" (no fault), "health", "app" or "all"
	until time.Time // when the fault ends by itself; zero = when switched off
}

// NewFaultInjector returns an injector with no fault active.
func NewFaultInjector(token string) *FaultInjector {
	return &FaultInjector{token: token}
}

// Middleware answers 503 for the requests the active fault covers and passes
// every other request on to the next handler unchanged.
func (f *FaultInjector) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scope, _ := f.current()
		if covers(scope, r.URL.Path) {
			http.Error(w, "injected fault ("+scope+")", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// covers reports whether a request for path fails under scope.
func covers(scope, path string) bool {
	if path == "/metrics" || strings.HasPrefix(path, "/admin/") {
		return false
	}
	isHealthCheck := path == "/healthz" || path == "/readyz"
	switch scope {
	case "health":
		return isHealthCheck
	case "app":
		return !isHealthCheck
	case "all":
		return true
	default: // "" = no fault
		return false
	}
}

// ServeHTTP is the control endpoint. Every call needs the header
// "X-Fault-Token: <token>".
//
//	GET    /admin/fault                    show the current fault
//	POST   /admin/fault?scope=health       start a fault: health, app or all,
//	POST   /admin/fault?scope=app&for=5m   optionally ending by itself
//	DELETE /admin/fault                    end the fault now
func (f *FaultInjector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// ConstantTimeCompare takes as long for a nearly right token as for a
	// wrong one, so response times don't reveal how much of a guess matched.
	sent := r.Header.Get("X-Fault-Token")
	if f.token == "" || subtle.ConstantTimeCompare([]byte(sent), []byte(f.token)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		// Nothing to change: the status line below is the answer.
	case http.MethodPost:
		scope := r.URL.Query().Get("scope")
		if scope != "health" && scope != "app" && scope != "all" {
			http.Error(w, "scope must be health, app or all", http.StatusBadRequest)
			return
		}
		var until time.Time // zero value: no end time
		if s := r.URL.Query().Get("for"); s != "" {
			d, err := time.ParseDuration(s)
			if err != nil || d <= 0 {
				http.Error(w, "for must be a positive duration such as 90s or 5m", http.StatusBadRequest)
				return
			}
			until = time.Now().Add(d)
		}
		f.set(scope, until)
	case http.MethodDelete:
		f.set("", time.Time{})
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	scope, until := f.current()
	fmt.Fprintf(w, "%s target=%s host=%s\n", describe(scope, until), localAddr(r), hostname())
}

// set starts (or, with scope "", ends) a fault and logs the change, so the
// moment shows up in the container's logs next to the alarms it causes.
func (f *FaultInjector) set(scope string, until time.Time) {
	f.mu.Lock()
	f.scope, f.until = scope, until
	f.mu.Unlock()
	log.Printf("fault injection: %s", describe(scope, until))
}

// current returns the active fault, clearing it first if its time is up.
func (f *FaultInjector) current() (string, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scope != "" && !f.until.IsZero() && !time.Now().Before(f.until) {
		log.Printf("fault injection: %s fault expired", f.scope)
		f.scope, f.until = "", time.Time{}
	}
	return f.scope, f.until
}

// describe renders a fault as key=value text for responses and logs.
func describe(scope string, until time.Time) string {
	switch {
	case scope == "":
		return "fault=none"
	case until.IsZero():
		return "fault=" + scope + " ends=manual"
	default:
		return "fault=" + scope + " ends=" + until.UTC().Format(time.RFC3339)
	}
}

// localAddr is the address the request arrived on. Behind the ALB that is
// the task's private IP and port: the target ID that
// `aws elbv2 describe-target-health` lists.
func localAddr(r *http.Request) string {
	if addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		return addr.String()
	}
	return "unknown"
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}