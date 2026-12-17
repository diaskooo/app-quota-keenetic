package router

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

// keeneticAuth emulates /auth of the router's web interface: the challenge is bound to the session cookie.
func keeneticAuth(t *testing.T, login, password string) http.Handler {
	t.Helper()
	const realm, challenge, cookie = "Keenetic Hero 4G", "ABCDEFGHIJKLMNOP", "s1"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: cookie, Path: "/"})
			w.Header().Set("X-NDM-Realm", realm)
			w.Header().Set("X-NDM-Challenge", challenge)
			w.WriteHeader(http.StatusUnauthorized)
		case http.MethodPost:
			if c, err := r.Cookie("sid"); err != nil || c.Value != cookie {
				w.WriteHeader(http.StatusUnauthorized) // challenge of another session
				return
			}
			var req struct{ Login, Password string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sum := md5.Sum([]byte(login + ":" + realm + ":" + password))
			want := sha256.Sum256([]byte(challenge + hex.EncodeToString(sum[:])))
			if req.Login != login || req.Password != hex.EncodeToString(want[:]) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		}
	})
}

func TestAuthenticate(t *testing.T) {
	srv := httptest.NewServer(keeneticAuth(t, "parent", "s3cret"))
	defer srv.Close()
	c := NewRCI(srv.URL + "/rci/")
	c.AuthEndpoint = srv.URL + "/auth"

	tests := []struct {
		name, login, password string
		want                  error
	}{
		{"valid", "parent", "s3cret", nil},
		{"wrong password", "parent", "nope", ErrBadCredentials},
		{"unknown user", "kid", "s3cret", ErrBadCredentials},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := c.Authenticate(context.Background(), tt.login, tt.password); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestAuthenticateRefusesEndpointWithoutChallenge(t *testing.T) {
	// an endpoint that lets anyone in (e.g. the unauthenticated port 79) must not turn into "password accepted"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	c := NewRCI(srv.URL + "/rci/")
	c.AuthEndpoint = srv.URL + "/auth"
	err := c.Authenticate(context.Background(), "parent", "anything")
	if err == nil || errors.Is(err, ErrBadCredentials) || !strings.Contains(err.Error(), "HTTP 200") {
		t.Errorf("err = %v, want a refusal", err)
	}
}

// ndw4Server emulates x-ndw4-interactive of KeeneticOS 5 (the server side of Authenticate's exchange) and,
// when legacy is set, also accepts x-ndw2 for that password — a password stored by older firmware.
type ndw4Server struct {
	login, password string // the ndw4 verifier
	legacy          string // password accepted only by ndw2 ("" = ndw2 accepts nothing)
	iter, memcost   uint32
	phase3          int    // signature-proof requests received
	proofStatus     int    // answer to the proof instead of 401 with the signature (0 = as the router does)
	lastN1          string // client nonce of phase 1
}

func (s *ndw4Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const realm, challenge, cookie = "Keenetic Hero 4G", "ABCDEFGHIJKLMNOP", "s1"
	salt := []byte("0123456789abcdef")
	saltB := base64.StdEncoding.EncodeToString(salt)
	const n2 = "server-nonce"
	setData := func(v any) {
		b, _ := json.Marshal(v)
		w.Header().Set("X-NDM-Data", base64.StdEncoding.EncodeToString(b))
	}
	if r.Method == http.MethodGet {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: cookie, Path: "/"})
		w.Header().Add("WWW-Authenticate", `x-ndw2-interactive realm="`+realm+`" challenge="`+challenge+`"`)
		w.Header().Add("WWW-Authenticate", `x-ndw4-interactive endpoint="/auth" data="e30="`)
		w.Header().Set("X-NDM-Realm", realm)
		w.Header().Set("X-NDM-Challenge", challenge)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if c, err := r.Cookie("sid"); err != nil || c.Value != cookie {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req map[string]string
	json.NewDecoder(r.Body).Decode(&req)
	msg := func(n1 string) string {
		return "login1=" + req["login"] + ",nonce1=" + n1 + ";iter2=" + itoa(s.iter) + ",memcost2=" + itoa(s.memcost) +
			",nonce2=" + n2 + ",salt2=" + saltB + ";login3=" + req["login"] + ",nonce3=" + n2
	}
	switch {
	case req["proof"] != "" && s.proofStatus != 0:
		w.WriteHeader(s.proofStatus)
	case req["proof"] != "":
		key := argon2.IDKey([]byte(s.password), salt, s.iter, s.memcost, 1, 64) // only after phase 1 was accepted
		ck, sk := hmacSHA3(key, ndw4ClientKey), hmacSHA3(key, ndw4ServerKey)
		stored := sha3.Sum512(ck)
		m := msg(s.lastN1)
		proof, _ := base64.StdEncoding.DecodeString(req["proof"])
		gotStored := sha3.Sum512(xorBytes(proof, hmacSHA3(stored[:], m)))
		if req["login"] == s.login && gotStored == stored {
			setData(map[string]string{"signature": base64.StdEncoding.EncodeToString(hmacSHA3(sk, m))})
		} else {
			setData(map[string]string{"signature": base64.StdEncoding.EncodeToString(make([]byte, 64))}) // a decoy, as the router does
		}
		w.WriteHeader(http.StatusUnauthorized)
	case req["signature-proof"] != "":
		s.phase3++
		w.WriteHeader(http.StatusOK)
	case req["nonce"] != "":
		s.lastN1 = req["nonce"]
		setData(map[string]any{"salt": saltB, "nonce": n2, "iter": s.iter, "memcost": s.memcost})
		w.WriteHeader(http.StatusUnauthorized)
	default: // ndw2
		sum := md5.Sum([]byte(req["login"] + ":" + realm + ":" + s.legacy))
		want := sha256.Sum256([]byte(challenge + hex.EncodeToString(sum[:])))
		if s.legacy != "" && req["login"] == s.login && req["password"] == hex.EncodeToString(want[:]) {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

func TestAuthenticateNDW4(t *testing.T) {
	tests := []struct {
		name, password string
		legacy         string
		memcost        uint32
		proofStatus    int
		want           error
		wantPhase3     int
		wantOther      bool // an error other than bad credentials
	}{
		{"valid", "s3cret", "", 8, 0, nil, 1, false},
		{"wrong password stops before phase 3", "nope", "", 8, 0, ErrBadCredentials, 0, false},
		{"old-firmware password falls back to ndw2", "old-pass", "old-pass", 8, 0, nil, 0, false},
		{"huge Argon2 memory is refused", "s3cret", "", 1 << 20, 0, nil, 0, true},
		// no signature checked: 200 to the proof is not a login, whatever the password
		{"200 to the proof is refused", "nope", "", 8, http.StatusOK, nil, 0, true},
		{"403 to the proof", "nope", "", 8, http.StatusForbidden, ErrBadCredentials, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &ndw4Server{login: "parent", password: "s3cret", legacy: tt.legacy, iter: 2, memcost: tt.memcost, proofStatus: tt.proofStatus}
			srv := httptest.NewServer(s)
			defer srv.Close()
			c := NewRCI(srv.URL + "/rci/")
			c.AuthEndpoint = srv.URL + "/auth"
			err := c.Authenticate(context.Background(), "parent", tt.password)
			switch {
			case tt.wantOther:
				if err == nil || errors.Is(err, ErrBadCredentials) {
					t.Errorf("err = %v, want a refusal", err)
				}
			case !errors.Is(err, tt.want):
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if s.phase3 != tt.wantPhase3 {
				t.Errorf("signature-proof requests = %d, want %d", s.phase3, tt.wantPhase3)
			}
		})
	}
}

func TestAuthenticateFallsBackToHomeAddress(t *testing.T) {
	answer := func(code int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) })
	}
	router := func() http.Handler { return &ndw4Server{login: "parent", password: "s3cret", iter: 2, memcost: 8} }
	tests := []struct {
		name         string
		main, home   http.Handler // home nil = no home-network address
		password     string
		want         error
		wantErr      string // text of an error other than bad credentials
		wantHomeUsed bool
	}{
		{"remote access closed", answer(http.StatusForbidden), router(), "s3cret", nil, "", true},
		{"remote access closed, wrong password", answer(http.StatusForbidden), router(), "nope", ErrBadCredentials, "", true},
		{"main endpoint works", router(), router(), "s3cret", nil, "", false},
		{"wrong password is not tried twice", router(), router(), "nope", ErrBadCredentials, "", false},
		{"no home address", answer(http.StatusForbidden), nil, "s3cret", nil, "HTTP 403", false},
		{"both refuse", answer(http.StatusForbidden), answer(http.StatusForbidden), "s3cret", nil, "HTTP 403", true},
		// an endpoint that asks for no password must not let anybody in, the home address included
		{"home address without a challenge", answer(http.StatusForbidden), answer(http.StatusOK), "s3cret", nil, "HTTP 200", true},
		{"only 403 falls back", answer(http.StatusOK), router(), "s3cret", nil, "HTTP 200", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			main := httptest.NewServer(tt.main)
			defer main.Close()
			c := NewRCI(main.URL + "/rci/")
			c.AuthEndpoint = main.URL + "/auth"
			homeUsed := false
			c.AuthFallback = func() string { return "" }
			if tt.home != nil {
				home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					homeUsed = true
					tt.home.ServeHTTP(w, r)
				}))
				defer home.Close()
				c.AuthFallback = func() string { return home.URL + "/auth" }
			}
			err := c.Authenticate(context.Background(), "parent", tt.password)
			if tt.wantErr != "" {
				if err == nil || errors.Is(err, ErrBadCredentials) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("err = %v, want %q", err, tt.wantErr)
				}
			} else if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if homeUsed != tt.wantHomeUsed {
				t.Errorf("home address used = %v, want %v", homeUsed, tt.wantHomeUsed)
			}
		})
	}
}
