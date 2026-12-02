package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
)

// Sign-in: the page shows its own form, the router checks the password of a Keenetic user (the same accounts
// as the router's web interface), and the server issues a session cookie. Sessions live in memory: after
// a restart of the service everybody signs in again. Nothing is written to flash.
const (
	sessionCookie = "aq_session"
	sessionTTL    = 30 * 24 * time.Hour
	maxSessions   = 32 // a home has a handful of phones and computers; the oldest session goes first
	maxFailures   = 5  // wrong passwords in a row from one client before its sign-in pauses
	lockoutPeriod = 5 * time.Minute
	maxClients    = 256 // failure counters kept; a home network has far fewer devices
	// maxTotalFailures wrong passwords from all clients together within lockoutPeriod pause every sign-in:
	// a device that keeps changing its address gets no more than this many guesses.
	maxTotalFailures = 20
)

type session struct {
	login   string
	expires time.Time
}

type sessions struct {
	now     func() time.Time
	loginMu sync.Mutex // one password check at a time: the failure counter cannot be raced past

	mu    sync.Mutex
	m     map[string]session
	fails map[string]*clientFails // by client address

	recent      []time.Time // wrong passwords from all clients within lockoutPeriod, oldest first
	globalUntil time.Time   // all sign-ins paused until then
}

// clientFails counts wrong passwords from one client address. Counting per client keeps a device on the home
// network from locking everybody out by typing wrong passwords. Everything that comes through the KeenDNS proxy
// has the proxy's address (127.0.0.1) and shares one counter: the proxy does not pass the real one on.
type clientFails struct {
	n           int
	last        time.Time
	lockedUntil time.Time
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, m: map[string]session{}, fails: map[string]*clientFails{}}
}

// clientAddr is the address failures are counted by.
func clientAddr(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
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

// locked returns how long sign-in stays paused for the client after too many wrong passwords
// (its own or, past maxTotalFailures, of all clients).
func (s *sessions) locked(client string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	until := s.globalUntil
	if f := s.fails[client]; f != nil && f.lockedUntil.After(until) {
		until = f.lockedUntil
	}
	return until.Sub(s.now())
}

func (s *sessions) failed(client string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fails[client]
	if f == nil || now.Sub(f.last) >= lockoutPeriod { // an old miss is forgotten
		if len(s.fails) >= maxClients {
			s.pruneFailsLocked(now)
		}
		f = &clientFails{}
		s.fails[client] = f
	}
	f.n++
	f.last = now
	if f.n >= maxFailures {
		f.n = 0
		f.lockedUntil = now.Add(lockoutPeriod)
	}

	keep := 0
	for keep < len(s.recent) && now.Sub(s.recent[keep]) >= lockoutPeriod {
		keep++
	}
	s.recent = append(s.recent[keep:], now)
	if len(s.recent) >= maxTotalFailures {
		s.recent = s.recent[:0]
		s.globalUntil = now.Add(lockoutPeriod)
	}
}

// pruneFailsLocked forgets counters that no longer matter; when all still do, the oldest one goes,
// an unlocked client before a locked one (flooding from many addresses must not lift a lockout).
func (s *sessions) pruneFailsLocked(now time.Time) {
	victim, victimLocked := "", false
	for c, f := range s.fails {
		isLocked := now.Before(f.lockedUntil)
		if now.Sub(f.last) >= lockoutPeriod && !isLocked {
			delete(s.fails, c)
			continue
		}
		if victim == "" || (victimLocked && !isLocked) ||
			(victimLocked == isLocked && f.last.Before(s.fails[victim].last)) {
			victim, victimLocked = c, isLocked
		}
	}
	if len(s.fails) >= maxClients && victim != "" {
		delete(s.fails, victim)
	}
}

func (s *sessions) succeeded(client string) {
	s.mu.Lock()
	delete(s.fails, client)
	s.mu.Unlock()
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
		client := clientAddr(r)
		s.loginMu.Lock()
		defer s.loginMu.Unlock()
		if d := s.locked(client); d > 0 {
			w.Header().Set("Retry-After", fmt.Sprint(int(d.Seconds())+1))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("слишком много неудачных попыток — повторите через %d мин", int(d.Minutes())+1))
			return
		}
		err := c.Login(r.Context(), req.Login, req.Password)
		switch {
		case errors.Is(err, router.ErrBadCredentials):
			s.failed(client)
			writeError(w, http.StatusUnauthorized, "Неверное имя пользователя или пароль")
			return
		case errors.Is(err, service.ErrNoWebAccess):
			// the password was right: not a guess, not counted
			writeError(w, http.StatusForbidden, "У этого пользователя нет доступа к веб-интерфейсу роутера — войдите учётной записью администратора")
			return
		case err != nil:
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		s.succeeded(client)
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
