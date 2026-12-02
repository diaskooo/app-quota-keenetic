package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
)

// Sign-in: the page shows its own form, the router checks the password of a Keenetic user (the same accounts
// as the router's web interface), and the server issues a session cookie. Sessions live in memory: after
// a restart of the service everybody signs in again. Nothing is written to flash.
const (
	sessionCookie = "aq_session"
	sessionTTL    = 30 * 24 * time.Hour
	maxSessions   = 32 // a home has a handful of phones and computers; the oldest session goes first
	maxFailures   = 5  // wrong passwords in a row before sign-in pauses
	lockoutPeriod = 5 * time.Minute
)

type session struct {
	login   string
	expires time.Time
}

type sessions struct {
	now     func() time.Time
	loginMu sync.Mutex // one password check at a time: the failure counter cannot be raced past

	mu          sync.Mutex
	m           map[string]session
	failures    int
	lockedUntil time.Time
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, m: map[string]session{}}
}

func (s *sessions) create(login string) (string, time.Time, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", time.Time{}, fmt.Errorf("session token: %w", err)
	}
	token := hex.EncodeToString(b[:])
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, x := range s.m {
		if !now.Before(x.expires) {
			delete(s.m, t)
		}
	}
	for len(s.m) >= maxSessions {
		oldest := ""
		for t, x := range s.m {
			if oldest == "" || x.expires.Before(s.m[oldest].expires) {
				oldest = t
			}
		}
		delete(s.m, oldest)
	}
	exp := now.Add(sessionTTL)
	s.m[token] = session{login: login, expires: exp}
	s.failures, s.lockedUntil = 0, time.Time{}
	return token, exp, nil
}

// lookup returns the login of a valid session.
func (s *sessions) lookup(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	x, ok := s.m[c.Value]
	if !ok {
		return "", false
	}
	if !s.now().Before(x.expires) {
		delete(s.m, c.Value)
		return "", false
	}
	return x.login, true
}

func (s *sessions) drop(r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.mu.Lock()
		delete(s.m, c.Value)
		s.mu.Unlock()
	}
}

// locked returns how long sign-in stays paused after too many wrong passwords.
func (s *sessions) locked() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lockedUntil.Sub(s.now())
}

func (s *sessions) failed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures++
	if s.failures >= maxFailures {
		s.failures = 0
		s.lockedUntil = s.now().Add(lockoutPeriod)
	}
}

type ctxKey int

const secureKey ctxKey = iota

// SecureCookies marks requests that reach the browser over HTTPS (the KeenDNS proxy in front of the loopback
// listener): their session cookie gets the Secure flag and is never sent over plain HTTP.
func SecureCookies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), secureKey, true)))
	})
}

func isSecure(r *http.Request) bool { v, _ := r.Context().Value(secureKey).(bool); return v }

// public API paths that work without a session; everything else under /api/ needs one. The page itself and
// its files are public: they hold no data, and the sign-in form is part of them.
func needsSession(p string) bool {
	p = path.Clean("/" + p)
	if p == "/api" || strings.HasPrefix(p, "/api/") {
		return p != "/api/login" && p != "/api/health"
	}
	return false
}

func (s *sessions) handleLogin(c Controller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Login    string `json:"login"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.Login == "" || req.Password == "" {
			writeError(w, http.StatusBadRequest, "введите имя пользователя и пароль")
			return
		}
		s.loginMu.Lock()
		defer s.loginMu.Unlock()
		if d := s.locked(); d > 0 {
			w.Header().Set("Retry-After", fmt.Sprint(int(d.Seconds())+1))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("слишком много неудачных попыток — повторите через %d мин", int(d.Minutes())+1))
			return
		}
		err := c.Login(r.Context(), req.Login, req.Password)
		switch {
		case errors.Is(err, router.ErrBadCredentials):
			s.failed()
			writeError(w, http.StatusUnauthorized, "Неверное имя пользователя или пароль")
			return
		case err != nil:
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		token, exp, err := s.create(req.Login)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: sessionCookie, Value: token, Path: "/", Expires: exp, MaxAge: int(sessionTTL.Seconds()),
			HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode,
		})
		writeJSON(w, http.StatusOK, map[string]string{"login": req.Login})
	}
}

func (s *sessions) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.drop(r)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// require lets through requests that do not need a session or carry a valid one.
func (s *sessions) require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if needsSession(r.URL.Path) {
			if _, ok := s.lookup(r); !ok {
				writeError(w, http.StatusUnauthorized, "требуется вход")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
