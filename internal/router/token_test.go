package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Synthetic tokens (56 characters like the real ones).
const (
	tokA = "AAAAaaaaBBBBbbbbCCCCccccDDDDddddEEEEeeeeFFFFffffGGGGgggg"
	tokB = "HHHHhhhhIIIIiiiiJJJJjjjjKKKKkkkkLLLLllllMMMMmmmmNNNNnnnn"
	tokC = "OOOOooooPPPPppppQQQQqqqqRRRRrrrrSSSSssssTTTTttttUUUUuuuu"
)

// tokenRouter emulates RCI with access tokens (behaviour seen on 5.02.B.5.0-4, docs/research-rci-tokens.md):
// a known X-NDMA-TKN → 200, an unknown one → 403, none → 200 while the obsolete loopback access is open,
// 401 once it is closed. /l79/ is the loopback RCI; /rci/ is RCI of the web interface (session cookie or
// token, never open); /auth is the login of keeneticAuth.
type tokenRouter struct {
	mu      sync.Mutex
	legacy  bool              // loopback RCI without a token still works
	tokens  map[int]tokenInfo // id -> token
	nextID  int
	seen    []string // X-NDMA-TKN of every loopback request ("" = none)
	session string   // cookie value of a logged-in web-interface session
	broken  bool     // tokens issued from now on are refused (the beta defect seen by awg-manager)
	tags    []string // tags of user admin in running-config
	down    bool     // loopback RCI does not answer (503)
}

type tokenInfo struct{ value, label, user string }

func newTokenRouter(legacy bool) *tokenRouter {
	return &tokenRouter{legacy: legacy, tokens: map[int]tokenInfo{}, nextID: 2, tags: []string{"cli", "http"}}
}

// cli emulates `ndmc -c <command>` (the CLI goes through the core socket, no token needed).
func (tr *tokenRouter) cli(command string) (string, error) {
	f := strings.Fields(command)
	switch {
	case len(f) == 4 && f[0] == "authentication" && f[2] == "generate":
		id, v := tr.generate(f[3])
		return fmt.Sprintf("\n            id: %d\n         value: \n                 %s\n\nCore::Security::Authenticator: Added a token for user \"admin\".\n\x1b[K", id, v), nil
	case len(f) == 4 && f[0] == "authentication" && f[2] == "delete":
		id, _ := strconv.Atoi(f[3])
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if _, ok := tr.tokens[id]; !ok {
			return "Core::Security::Authenticator error: no such token.\n\x1b[K", errors.New("exit status 1")
		}
		delete(tr.tokens, id)
		return "Core::Security::Authenticator: Removed a token for user \"admin\".\n\x1b[K", nil
	}
	return "Command::Base error[7405600]: no such command.\n\x1b[K", errors.New("exit status 1")
}

// add puts a token on the router (as made in its web interface or by an earlier run).
func (tr *tokenRouter) add(value, label string) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	id := tr.nextID
	tr.nextID++
	tr.tokens[id] = tokenInfo{value: value, label: label, user: "admin"}
	return id
}

// genTok is the value the fake router gives the token it issues with id.
func genTok(id int) string { return fmt.Sprintf("GEN%053d", id) }

// generate issues a token like "authentication token generate <label>".
func (tr *tokenRouter) generate(label string) (int, string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	id := tr.nextID
	tr.nextID++
	user := "admin"
	if tr.broken {
		user = "broken"
	}
	tr.tokens[id] = tokenInfo{value: genTok(id), label: label, user: user}
	return id, genTok(id)
}

func (tr *tokenRouter) labels() map[int]string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := map[int]string{}
	for id, t := range tr.tokens {
		out[id] = t.label
	}
	return out
}

func (tr *tokenRouter) known(v string) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, t := range tr.tokens {
		if t.value == v && t.user != "broken" {
			return true
		}
	}
	return false
}

func (tr *tokenRouter) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	auth := keeneticAuth(t, "admin", "s3cret")
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		auth.ServeHTTP(rec, r)
		if r.Method == http.MethodPost && rec.Code == http.StatusOK {
			if c, err := r.Cookie("sid"); err == nil {
				tr.mu.Lock()
				tr.session = c.Value
				tr.mu.Unlock()
			}
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
	})
	mux.HandleFunc("/l79/", func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get(TokenHeader)
		tr.mu.Lock()
		tr.seen = append(tr.seen, tok)
		legacy, down := tr.legacy, tr.down
		tr.mu.Unlock()
		switch {
		case down:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case tok != "" && !tr.known(tok):
			w.WriteHeader(http.StatusForbidden)
			return
		case tok == "" && !legacy:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tr.serveRCI(w, r)
	})
	mux.HandleFunc("/rci/", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("sid")
		tr.mu.Lock()
		ok := err == nil && tr.session != "" && c.Value == tr.session
		tr.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tr.serveRCI(w, r)
	})
	return mux
}

func (tr *tokenRouter) serveRCI(w http.ResponseWriter, r *http.Request) {
	var cmds []map[string]any
	if err := json.NewDecoder(r.Body).Decode(&cmds); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out := make([]any, len(cmds))
	for i, cmd := range cmds {
		out[i] = tr.answer(cmd)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (tr *tokenRouter) answer(cmd map[string]any) any {
	msg := func(st, text string) map[string]any {
		return map[string]any{"status": []map[string]string{{"status": st, "ident": "Core::Security::Authenticator", "message": text}}}
	}
	if p, ok := cmd["parse"].(string); ok {
		f := strings.Fields(p)
		switch {
		case len(f) == 4 && f[0] == "authentication" && f[2] == "generate":
			id, v := tr.generate(f[3])
			a := msg("message", `added a token for user "admin".`)
			a["id"], a["value"] = id, v
			return map[string]any{"parse": a}
		case len(f) == 4 && f[0] == "authentication" && f[2] == "delete":
			id, _ := strconv.Atoi(f[3])
			tr.mu.Lock()
			_, ok := tr.tokens[id]
			delete(tr.tokens, id)
			tr.mu.Unlock()
			if !ok {
				return map[string]any{"parse": msg("error", "no such token.")}
			}
			return map[string]any{"parse": msg("message", `removed a token for user "admin".`)}
		}
		return map[string]any{"parse": msg("error", "no such command")}
	}
	if s, ok := cmd["show"].(map[string]any); ok {
		if _, ok := s["rc"]; ok {
			tr.mu.Lock()
			tags := append([]string(nil), tr.tags...)
			tr.mu.Unlock()
			return map[string]any{"show": map[string]any{"rc": map[string]any{"user": map[string]any{
				"admin": map[string]any{"tag": tags}}}}}
		}
		if _, ok := s["running-config"]; ok {
			lines := []string{"user admin"}
			tr.mu.Lock()
			for _, tag := range tr.tags {
				lines = append(lines, "    tag "+tag)
			}
			tr.mu.Unlock()
			lines = append(lines, "!")
			return map[string]any{"show": map[string]any{"running-config": map[string]any{"message": lines}}}
		}
		if _, ok := s["authentication"]; ok {
			list := map[string]any{}
			tr.mu.Lock()
			for id, t := range tr.tokens {
				list[strconv.Itoa(id)] = map[string]any{"id": id, "user": t.user, "user-data": t.label,
					"truncated-value": t.value[:3] + "..." + t.value[len(t.value)-3:], "expires": "never"}
			}
			tr.mu.Unlock()
			return map[string]any{"show": map[string]any{"authentication": map[string]any{"token": list}}}
		}
		return map[string]any{"show": map[string]any{"version": map[string]any{"release": "5.02.B.5.0-4"}}}
	}
	return map[string]any{}
}

// tokenClient is an RCI client for tr with a token file in a temp dir and a fake clock.
type tokenClient struct {
	c      *RCI
	tk     *Tokens
	now    time.Time
	issues int
	logs   []string
}

func newTokenClient(t *testing.T, tr *tokenRouter, issuer bool) (*tokenClient, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(tr.handler(t))
	t.Cleanup(srv.Close)
	tc := &tokenClient{now: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	tc.c = NewRCI(srv.URL + "/l79/")
	tc.c.AuthEndpoint = srv.URL + "/auth"
	tc.tk = &Tokens{
		Path: filepath.Join(t.TempDir(), "rci-token"),
		Now:  func() time.Time { return tc.now },
		Log:  func(f string, a ...any) { tc.logs = append(tc.logs, fmt.Sprintf(f, a...)) },
	}
	if issuer {
		tc.tk.CLI = func(ctx context.Context, command string) (string, error) {
			if strings.Contains(command, "generate") {
				tc.issues++
			}
			return tr.cli(command) // what ndmc does, through the core
		}
	}
	tc.c.Tokens = tc.tk
	return tc, srv
}

func (tc *tokenClient) query(t *testing.T) error {
	t.Helper()
	_, err := tc.c.do(context.Background(), []any{show(nil, "version")})
	return err
}

func readTokenFile(t *testing.T, path string) Token {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("token file: %v", err)
	}
	var tok Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		t.Fatalf("token file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("token file mode = %v, want 0600", fi.Mode().Perm())
		}
	}
	return tok
}

func TestTokensAccessModes(t *testing.T) {
	tests := []struct {
		name     string
		legacy   bool   // the router still accepts RCI without a token
		file     string // token file content ("" = none)
		onRouter bool   // the token in the file exists on the router
		issuer   bool
		wantErr  bool
		want     AccessMode
		wantSent string // X-NDMA-TKN of the last request
	}{
		{name: "old firmware, no issuer", legacy: true, want: AccessLegacy},
		{name: "token from file", legacy: true, file: `{"id":2,"value":"` + tokA + `","own":true}`, onRouter: true, want: AccessToken, wantSent: tokA},
		{name: "bare token written by hand", legacy: false, file: tokA + "\n", onRouter: true, want: AccessToken, wantSent: tokA},
		{name: "no token, issued at once", legacy: true, issuer: true, want: AccessToken, wantSent: genTok(2)},
		{name: "loopback closed, issued", legacy: false, issuer: true, want: AccessToken, wantSent: genTok(2)},
		{name: "token lost, legacy still open", legacy: true, file: tokB, want: AccessLegacy},
		{name: "token lost, re-issued", legacy: false, file: tokB, issuer: true, want: AccessToken, wantSent: genTok(2)},
		{name: "loopback closed, no way to issue", legacy: false, wantErr: true, want: AccessDenied},
		{name: "malformed file ignored", legacy: true, file: "not a token", want: AccessLegacy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTokenRouter(tt.legacy)
			tc, _ := newTokenClient(t, tr, tt.issuer)
			if tt.onRouter {
				tr.add(tokA, TokenLabel)
			}
			if tt.file != "" {
				if err := os.WriteFile(tc.tk.Path, []byte(tt.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := tc.query(t)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrRCIAuth) {
				t.Errorf("err = %v, want ErrRCIAuth", err)
			}
			if got := tc.c.Access().Mode; got != tt.want {
				t.Errorf("mode = %q, want %q", got, tt.want)
			}
			if tt.want != AccessDenied {
				if got := tr.seen[len(tr.seen)-1]; got != tt.wantSent {
					t.Errorf("last X-NDMA-TKN = %q, want %q", got, tt.wantSent)
				}
			}
		})
	}
}

func TestTokensDeniedMessage(t *testing.T) {
	tc, _ := newTokenClient(t, newTokenRouter(false), false)
	err := tc.query(t)
	var ae *AuthError
	if !errors.As(err, &ae) || ae.Code != http.StatusUnauthorized || ae.WithToken {
		t.Fatalf("err = %#v, want AuthError 401 without token", err)
	}
	// the status page shows this text: keep "rci: HTTP 401" (README) and a pointer to the settings block
	if s := err.Error(); !strings.HasPrefix(s, "rci: HTTP 401") || !strings.Contains(s, "Доступ к роутеру") {
		t.Errorf("message = %q", s)
	}
}

func TestTokensIssuedTokenSavedAndOldOnesDeleted(t *testing.T) {
	tr := newTokenRouter(false)
	old := tr.add(tokC, TokenLabel)       // left by an earlier install
	owner := tr.add(tokB, "owner-script") // somebody else's token: never touched
	tc, _ := newTokenClient(t, tr, true)
	if err := tc.query(t); err != nil {
		t.Fatal(err)
	}
	tok := readTokenFile(t, tc.tk.Path)
	if !tok.Own || tok.Value == "" || tok.ID == 0 {
		t.Fatalf("saved token = %+v, want own with id", tok)
	}
	labels := tr.labels()
	if _, ok := labels[old]; ok {
		t.Errorf("old appquota token %d still on the router", old)
	}
	if labels[owner] != "owner-script" {
		t.Errorf("owner's token deleted: %v", labels)
	}
	if labels[tok.ID] != TokenLabel {
		t.Errorf("new token %d not on the router: %v", tok.ID, labels)
	}
	if a := tc.c.Access(); a.Mode != AccessToken || a.TokenID != tok.ID || !a.Own || a.IssuedAt.IsZero() {
		t.Errorf("access = %+v", a)
	}
	for _, l := range tc.logs {
		if strings.Contains(l, tok.Value) {
			t.Errorf("token value in the log: %q", l)
		}
	}
}

func TestTokensIssueRateLimited(t *testing.T) {
	tr := newTokenRouter(false)
	tc, _ := newTokenClient(t, tr, true)
	tc.tk.CLI = func(ctx context.Context, command string) (string, error) {
		tc.issues++
		return "Command::Base error[7405600]: no such command: token.\n\x1b[K", errors.New("exit status 1")
	}
	for range 3 {
		if err := tc.query(t); !errors.Is(err, ErrRCIAuth) {
			t.Fatalf("err = %v, want ErrRCIAuth", err)
		}
	}
	if tc.issues != 1 {
		t.Errorf("issue attempts = %d, want 1 within the retry interval", tc.issues)
	}
	if a := tc.c.Access(); !strings.Contains(a.Error, "no such command") {
		t.Errorf("access error = %q", a.Error)
	}
	tc.now = tc.now.Add(issueRetryDenied)
	tc.query(t)
	if tc.issues != 2 {
		t.Errorf("issue attempts = %d after the retry interval, want 2", tc.issues)
	}
}

func TestTokensLegacyRetryIsRare(t *testing.T) {
	// older firmware without tokens: one attempt per start, then once a day
	tc, _ := newTokenClient(t, newTokenRouter(true), true)
	tc.tk.CLI = func(ctx context.Context, command string) (string, error) {
		tc.issues++
		return "Command::Base error[7405600]: no such command: token.\n", errors.New("exit status 1")
	}
	for range 3 {
		if err := tc.query(t); err != nil {
			t.Fatal(err)
		}
	}
	tc.now = tc.now.Add(time.Hour)
	tc.query(t)
	if tc.issues != 1 {
		t.Errorf("issue attempts = %d, want 1", tc.issues)
	}
	if got := tc.c.Access().Mode; got != AccessLegacy {
		t.Errorf("mode = %q, want legacy", got)
	}
}

func TestSetAccessToken(t *testing.T) {
	ctx := context.Background()
	t.Run("owner's token replaces appquota's", func(t *testing.T) {
		tr := newTokenRouter(false)
		tc, _ := newTokenClient(t, tr, true)
		if err := tc.query(t); err != nil { // issues appquota's token
			t.Fatal(err)
		}
		ownID := readTokenFile(t, tc.tk.Path).ID
		manual := tr.add(tokB, "")
		if err := tc.c.SetAccessToken(ctx, " "+tokB+" "); err != nil {
			t.Fatal(err)
		}
		if tok := readTokenFile(t, tc.tk.Path); tok.Value != tokB || tok.Own {
			t.Errorf("saved = %+v, want the owner's token", tok)
		}
		labels := tr.labels()
		if _, ok := labels[ownID]; ok {
			t.Errorf("appquota's token %d not deleted", ownID)
		}
		if _, ok := labels[manual]; !ok {
			t.Errorf("owner's token deleted")
		}
		if err := tc.query(t); err != nil || tr.seen[len(tr.seen)-1] != tokB {
			t.Errorf("request after set: err %v, token %q", err, tr.seen[len(tr.seen)-1])
		}
	})
	t.Run("malformed", func(t *testing.T) {
		tc, _ := newTokenClient(t, newTokenRouter(true), false)
		if err := tc.c.SetAccessToken(ctx, "a b"); !errors.Is(err, ErrBadToken) {
			t.Errorf("err = %v, want ErrBadToken", err)
		}
	})
	t.Run("rejected by the router", func(t *testing.T) {
		tc, _ := newTokenClient(t, newTokenRouter(true), false)
		if err := tc.c.SetAccessToken(ctx, tokC); !errors.Is(err, ErrBadToken) {
			t.Errorf("err = %v, want ErrBadToken", err)
		}
		if _, err := os.Stat(tc.tk.Path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a rejected token was saved")
		}
	})
	t.Run("issue again", func(t *testing.T) {
		tr := newTokenRouter(false)
		tc, _ := newTokenClient(t, tr, true)
		tc.query(t)
		first := readTokenFile(t, tc.tk.Path)
		if err := tc.c.SetAccessToken(ctx, ""); err == nil {
			t.Errorf("issued again within a minute")
		}
		tc.now = tc.now.Add(issueMinInterval)
		if err := tc.c.SetAccessToken(ctx, ""); err != nil {
			t.Fatal(err)
		}
		second := readTokenFile(t, tc.tk.Path)
		if second.ID == first.ID {
			t.Errorf("same token after issue again")
		}
		if _, ok := tr.labels()[first.ID]; ok {
			t.Errorf("previous token %d not deleted", first.ID)
		}
	})
	t.Run("own token entered again", func(t *testing.T) {
		tr := newTokenRouter(false)
		tc, _ := newTokenClient(t, tr, true)
		if err := tc.query(t); err != nil {
			t.Fatal(err)
		}
		own := readTokenFile(t, tc.tk.Path)
		if err := tc.c.SetAccessToken(ctx, tokC); err == nil { // a wrong one first: its error is shown
			t.Fatal("a token unknown to the router was accepted")
		}
		if err := tc.c.SetAccessToken(ctx, own.Value); err != nil {
			t.Fatal(err)
		}
		if e := tc.c.Access().Error; e != "" {
			t.Errorf("error still shown: %q", e)
		}
		if _, ok := tr.labels()[own.ID]; !ok {
			t.Fatalf("the token in use was deleted on the router")
		}
		if tok := readTokenFile(t, tc.tk.Path); tok != own {
			t.Errorf("saved = %+v, want %+v unchanged", tok, own)
		}
		if err := tc.query(t); err != nil {
			t.Errorf("request after entering it again: %v", err)
		}
	})
	t.Run("new token not saved", func(t *testing.T) {
		tr := newTokenRouter(false)
		tc, _ := newTokenClient(t, tr, true)
		if err := tc.query(t); err != nil {
			t.Fatal(err)
		}
		first := readTokenFile(t, tc.tk.Path)
		os.Remove(tc.tk.Path)
		if err := os.Mkdir(tc.tk.Path, 0o700); err != nil { // the token file cannot be replaced
			t.Fatal(err)
		}
		tc.now = tc.now.Add(issueMinInterval)
		if err := tc.c.SetAccessToken(ctx, ""); err == nil {
			t.Fatal("issue reported success although the token was not saved")
		}
		if e := tc.c.Access().Error; !strings.Contains(e, "не сохранён") {
			t.Errorf("access error = %q", e)
		}
		// the new token works in this run; the previous one stays: the next start may find only it in the file
		labels := tr.labels()
		if len(labels) != 2 || labels[first.ID] != TokenLabel {
			t.Errorf("tokens = %v, want the previous one kept besides the new one", labels)
		}
		if err := tc.query(t); err != nil || tr.seen[len(tr.seen)-1] == first.Value {
			t.Errorf("request after the failure: err %v, sent the previous token", err)
		}
	})
}

func TestRevokeAccessToken(t *testing.T) {
	tr := newTokenRouter(false)
	stale := tr.add(tokC, TokenLabel)
	owner := tr.add(tokB, "owner-script")
	tc, _ := newTokenClient(t, tr, true)
	if err := tc.query(t); err != nil {
		t.Fatal(err)
	}
	if err := tc.c.RevokeAccessToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	labels := tr.labels()
	if len(labels) != 1 || labels[owner] != "owner-script" {
		t.Errorf("tokens left = %v, want only the owner's (stale %d)", labels, stale)
	}
	if _, err := os.Stat(tc.tk.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("token file kept")
	}
	// after uninstall nothing issues new tokens
	issues := tc.issues
	tc.now = tc.now.Add(24 * time.Hour)
	tc.query(t)
	if tc.issues != issues {
		t.Errorf("a token was issued after revoke")
	}
}

// RCI fails during the revocation: the token (admin rights) stays valid on the router, so its file is kept and a
// retry deletes it.
func TestRevokeAccessTokenRetryAfterFailure(t *testing.T) {
	tr := newTokenRouter(false)
	tc, _ := newTokenClient(t, tr, true)
	if err := tc.query(t); err != nil {
		t.Fatal(err)
	}
	tr.mu.Lock()
	tr.down = true
	tr.mu.Unlock()
	if err := tc.c.RevokeAccessToken(context.Background()); err == nil {
		t.Fatal("revoke reported success although the router did not answer")
	}
	if len(tr.labels()) != 1 {
		t.Fatalf("tokens on the router = %v, want appquota's still there", tr.labels())
	}
	if _, err := os.Stat(tc.tk.Path); err != nil {
		t.Fatalf("token file removed although the token is still valid: %v", err)
	}
	tr.mu.Lock()
	tr.down = false
	tr.mu.Unlock()
	if err := tc.c.RevokeAccessToken(context.Background()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(tr.labels()) != 0 {
		t.Errorf("tokens left after the retry: %v", tr.labels())
	}
	if _, err := os.Stat(tc.tk.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("token file kept after the retry")
	}
}

func TestAuthenticateIssuesTokenThroughSession(t *testing.T) {
	// loopback RCI closed and ndmc gone: the web-interface session of a login issues the token
	tr := newTokenRouter(false)
	tc, _ := newTokenClient(t, tr, false)
	if err := tc.query(t); !errors.Is(err, ErrRCIAuth) {
		t.Fatalf("err = %v, want ErrRCIAuth", err)
	}
	if err := tc.c.Authenticate(context.Background(), "admin", "wrong"); !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if len(tr.labels()) != 0 {
		t.Fatalf("token issued for a wrong password")
	}
	if err := tc.c.Authenticate(context.Background(), "admin", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if tok := readTokenFile(t, tc.tk.Path); !tok.Own || tr.labels()[tok.ID] != TokenLabel {
		t.Errorf("token %+v not issued through the session", tok)
	}
	if err := tc.query(t); err != nil {
		t.Errorf("request after login: %v", err)
	}
	if got := tc.c.Access().Mode; got != AccessToken {
		t.Errorf("mode = %q", got)
	}
}

func TestAuthenticateIssuesTokenThroughHomeAddress(t *testing.T) {
	// remote access closed: /auth on the loopback answers 403, the token is issued where the login succeeded
	tr := newTokenRouter(false)
	tc, srv := newTokenClient(t, tr, false)
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer closed.Close()
	tc.c.AuthEndpoint = closed.URL + "/auth"
	tc.c.AuthFallback = func() string { return srv.URL + "/auth" }
	if err := tc.query(t); !errors.Is(err, ErrRCIAuth) {
		t.Fatalf("err = %v, want ErrRCIAuth", err)
	}
	if err := tc.c.Authenticate(context.Background(), "admin", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := tc.query(t); err != nil {
		t.Errorf("request after login: %v", err)
	}
}

func TestParseNdmcToken(t *testing.T) {
	tests := []struct {
		name, out string
		want      Token
		wantErr   string
	}{
		{name: "issued (5.02.B.5.0-4)",
			out:  "\n            id: 2\n         value: \n                 " + tokA + "\n\nCore::Security::Authenticator: Added a token for user \"admin\".\n\x1b[K",
			want: Token{ID: 2, Value: tokA}},
		{name: "same line", out: "id: 7\nvalue: " + tokB + "\n", want: Token{ID: 7, Value: tokB}},
		{name: "no such command", out: "Command::Base error[7405600]: no such command: token.\n\x1b[K", wantErr: "no such command"},
		{name: "empty", out: "", wantErr: "пустой ответ"},
		// a token without its id is not taken, and the error must not quote it (it goes to the log and status)
		{name: "value first, no id", out: "value: " + tokA + "\n", wantErr: "ответ не разобран"},
		{name: "value on the next line, no id", out: "\n   value: \n      " + tokA + "\n", wantErr: "ответ не разобран"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseNdmcToken(tt.out)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("err = %v, want %q", err, tt.wantErr)
				}
				if err != nil && (strings.Contains(err.Error(), tokA) || strings.Contains(err.Error(), tokB)) {
					t.Errorf("error quotes the token: %v", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestPrepareAccessIssuesBeforeFirstRequest(t *testing.T) {
	tr := newTokenRouter(true)
	tc, _ := newTokenClient(t, tr, true)
	tc.c.PrepareAccess(context.Background())
	if tok := readTokenFile(t, tc.tk.Path); tok.ID == 0 {
		t.Fatalf("no token issued: %+v", tok)
	}
	n := tc.issues
	if err := tc.query(t); err != nil {
		t.Fatal(err)
	}
	if tc.issues != n || tr.seen[len(tr.seen)-1] == "" {
		t.Errorf("first request: issues %d→%d, token %q; want the prepared token", n, tc.issues, tr.seen[len(tr.seen)-1])
	}
}

func TestFreshTokenThatFailsIsDeleted(t *testing.T) {
	// the router refuses every fresh token: each attempt must not leave one more admin token behind
	tr := newTokenRouter(false)
	tr.broken = true
	tc, _ := newTokenClient(t, tr, true)
	for range 3 {
		if err := tc.query(t); !errors.Is(err, ErrRCIAuth) {
			t.Fatalf("err = %v, want ErrRCIAuth", err)
		}
		tc.now = tc.now.Add(issueRetryDenied)
	}
	if tc.issues != 3 {
		t.Errorf("issue attempts = %d, want 3 (one per retry interval)", tc.issues)
	}
	if left := tr.labels(); len(left) != 0 {
		t.Errorf("tokens left on the router: %v", left)
	}
	if _, err := os.Stat(tc.tk.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused token was saved")
	}
	if got := tc.c.Access(); got.Mode != AccessDenied || !strings.Contains(got.Error, "не работает") {
		t.Errorf("access = %+v, want denied with the reason", got)
	}
}

func TestSessionIssueNeedsWebAccess(t *testing.T) {
	// a Keenetic user without the web interface (tag http) gets no token, even with the right password
	tr := newTokenRouter(false)
	tr.tags = []string{"vpn"}
	tc, _ := newTokenClient(t, tr, false)
	tc.query(t)
	if err := tc.c.Authenticate(context.Background(), "admin", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if left := tr.labels(); len(left) != 0 {
		t.Errorf("token issued for a user without web access: %v", left)
	}
	if got := tc.c.Access().Mode; got != AccessDenied {
		t.Errorf("mode = %q, want denied", got)
	}
}

// A redirect from the RCI address is not followed: the access token must not reach another server.
func TestRCIDoesNotFollowRedirects(t *testing.T) {
	var leaked sync.Mutex
	got := ""
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Lock()
		got = r.Header.Get(TokenHeader) + "|reached"
		leaked.Unlock()
	}))
	defer other.Close()
	rci := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/rci/", http.StatusTemporaryRedirect)
	}))
	defer rci.Close()
	c := NewRCI(rci.URL + "/rci/")
	c.Tokens = &Tokens{Path: filepath.Join(t.TempDir(), "rci-token"), Now: time.Now, Log: func(string, ...any) {}}
	if err := writeFileAtomic(c.Tokens.Path, []byte(`{"value":"`+tokB+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.do(context.Background(), []any{show(nil, "version")}); err == nil {
		t.Error("a redirect answer was taken for a result")
	}
	leaked.Lock()
	defer leaked.Unlock()
	if got != "" {
		t.Errorf("request reached the redirect target (token %q)", got)
	}
}
