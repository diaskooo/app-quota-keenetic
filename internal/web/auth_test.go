package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testNow() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

// clock is a settable fake clock.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// login signs in and returns the session cookie (nil when the server set none).
func login(h http.Handler, user, password string) (*httptest.ResponseRecorder, *http.Cookie) {
	rec := do(h, http.MethodPost, "/api/login", `{"login":"`+user+`","password":"`+password+`"}`, true)
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return rec, c
		}
	}
	return rec, nil
}

// withCookie sends every request with the cookie.
func withCookie(h http.Handler, c *http.Cookie) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(c)
		h.ServeHTTP(w, r)
	})
}

// signedIn returns the handler as seen by a browser that has signed in.
func signedIn(t *testing.T, c Controller) http.Handler {
	t.Helper()
	h := NewHandler(c, testNow)
	rec, cookie := login(h, "parent", "s3cret")
	if cookie == nil {
		t.Fatalf("login: code=%d body=%s", rec.Code, rec.Body)
	}
	return withCookie(h, cookie)
}

func TestAPIRequiresSession(t *testing.T) {
	h := NewHandler(&fakeCtl{st: healthy()}, testNow)
	for _, p := range []string{"/api/status", "/api/config", "/api/hosts", "/api/session", "/api/nope", "/api/../api/status"} {
		if rec := do(h, http.MethodGet, p, "", false); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without session: code = %d, want 401", p, rec.Code)
		}
	}
	f := &fakeCtl{st: healthy()}
	if rec := do(NewHandler(f, testNow), http.MethodPost, "/api/pause", `{"paused":true}`, true); rec.Code != http.StatusUnauthorized || len(f.calls) != 0 {
		t.Errorf("POST without session: code = %d, calls = %v", rec.Code, f.calls)
	}
	// the page with the sign-in form is public
	for _, p := range []string{"/", "/app.js", "/style.css", "/manifest.json", "/sw.js"} {
		if rec := do(h, http.MethodGet, p, "", false); rec.Code != http.StatusOK {
			t.Errorf("GET %s: code = %d, want 200", p, rec.Code)
		}
	}
	// health: status code for monitoring, details only with a session
	rec := do(h, http.MethodGet, "/api/health", "", false)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Errorf("health without session: code=%d body=%s", rec.Code, rec.Body)
	}
	if rec := do(signedIn(t, &fakeCtl{st: healthy()}), http.MethodGet, "/api/health", "", false); !strings.Contains(rec.Body.String(), "last_poll") {
		t.Errorf("health with session lacks details: %s", rec.Body)
	}
}

func TestLogin(t *testing.T) {
	tests := []struct {
		name, user, password string
		loginErr             error
		code                 int
	}{
		{"valid", "parent", "s3cret", nil, http.StatusOK},
		{"wrong password", "parent", "nope", nil, http.StatusUnauthorized},
		{"empty password", "parent", "", nil, http.StatusBadRequest},
		{"router down", "parent", "s3cret", errors.New("connection refused"), http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewHandler(&fakeCtl{st: healthy(), loginErr: tt.loginErr}, testNow)
			rec, cookie := login(h, tt.user, tt.password)
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d: %s", rec.Code, tt.code, rec.Body)
			}
			if (cookie != nil) != (tt.code == http.StatusOK) {
				t.Fatalf("cookie = %v", cookie)
			}
			if cookie == nil {
				return
			}
			if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Secure {
				t.Errorf("cookie flags: %+v", cookie)
			}
			s := withCookie(h, cookie)
			if rec := do(s, http.MethodGet, "/api/session", "", false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"login":"parent"`) {
				t.Errorf("session: code=%d body=%s", rec.Code, rec.Body)
			}
		})
	}
}

func TestLoginRequiresCSRFHeader(t *testing.T) {
	rec := do(NewHandler(&fakeCtl{}, testNow), http.MethodPost, "/api/login", `{"login":"parent","password":"s3cret"}`, false)
	if rec.Code != http.StatusForbidden {
		t.Errorf("code = %d, want 403", rec.Code)
	}
}

func TestSecureCookieBehindHTTPSProxy(t *testing.T) {
	_, cookie := login(SecureCookies(NewHandler(&fakeCtl{}, testNow)), "parent", "s3cret")
	if cookie == nil || !cookie.Secure {
		t.Errorf("cookie = %+v, want Secure", cookie)
	}
}

func TestLogoutAndExpiry(t *testing.T) {
	clk := &clock{testNow()}
	h := NewHandler(&fakeCtl{st: healthy()}, clk.now)

	_, c1 := login(h, "parent", "s3cret")
	if rec := do(withCookie(h, c1), http.MethodPost, "/api/logout", "", true); rec.Code != http.StatusOK {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec := do(withCookie(h, c1), http.MethodGet, "/api/status", "", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("after logout: code = %d, want 401", rec.Code)
	}

	_, c2 := login(h, "parent", "s3cret")
	clk.t = clk.t.Add(sessionTTL - time.Minute)
	if rec := do(withCookie(h, c2), http.MethodGet, "/api/status", "", false); rec.Code != http.StatusOK {
		t.Errorf("before expiry: code = %d", rec.Code)
	}
	clk.t = clk.t.Add(time.Minute)
	if rec := do(withCookie(h, c2), http.MethodGet, "/api/status", "", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("after expiry: code = %d, want 401", rec.Code)
	}
}

func TestSessionLimitDropsOldest(t *testing.T) {
	clk := &clock{testNow()}
	h := NewHandler(&fakeCtl{st: healthy()}, clk.now)
	_, first := login(h, "parent", "s3cret")
	for range maxSessions {
		clk.t = clk.t.Add(time.Second)
		login(h, "parent", "s3cret")
	}
	if rec := do(withCookie(h, first), http.MethodGet, "/api/status", "", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("oldest session: code = %d, want 401", rec.Code)
	}
}

func TestLoginLockoutAfterWrongPasswords(t *testing.T) {
	clk := &clock{testNow()}
	h := NewHandler(&fakeCtl{st: healthy()}, clk.now)
	for i := range maxFailures {
		if rec, _ := login(h, "parent", "guess"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: code = %d", i, rec.Code)
		}
	}
	// even the right password waits: otherwise guessing just continues
	rec, cookie := login(h, "parent", "s3cret")
	if rec.Code != http.StatusTooManyRequests || cookie != nil || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("locked: code=%d cookie=%v", rec.Code, cookie)
	}
	clk.t = clk.t.Add(lockoutPeriod)
	if rec, cookie := login(h, "parent", "s3cret"); rec.Code != http.StatusOK || cookie == nil {
		t.Errorf("after lockout: code = %d", rec.Code)
	}
}
