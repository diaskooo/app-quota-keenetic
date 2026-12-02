package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RCI access tokens (KeeneticOS 5.2+). Unauthenticated RCI on the loopback is obsolete: the router logs
// "obsolete unauthenticated loopback RCI access will be removed soon, consider switching to access tokens".
// A token is sent in the X-NDMA-TKN header; the router answers 403 to a wrong or deleted token and 401 to a
// request without one once the loopback is closed. Checked on 5.02.B.5.0-4 (docs/research-rci-tokens.md):
//
//	ndmc -c "authentication token generate <label>"  → "id: 2\nvalue: <56 chars>\n\n…: added a token for user "admin"."
//	RCI {"parse": "authentication token generate <label>"} → {"parse": {"id": 3, "value": "…", "status": […]}}
//	RCI {"show": {"authentication": {"token": {}}}}   → {"…token": {"2": {"id", "user-data", "truncated-value", …}}}
//	RCI {"parse": "authentication token delete <id>"} → message "removed a token for user …"
//
// A token carries the rights of its user (admin for one issued through ndmc). Tokens are not part of the
// running or startup configuration.

// TokenHeader is the HTTP header that carries an RCI access token.
const TokenHeader = "X-NDMA-TKN"

// TokenLabel is the user-data of the tokens appquota issues: only these are replaced and revoked by appquota.
const TokenLabel = "appquota"

// DefaultNdmc is the router's CLI client. It is part of the firmware (not Entware) and talks to the core over a
// local socket, so it works when RCI over HTTP refuses requests without a token.
const DefaultNdmc = "/bin/ndmc"

// Retry intervals of automatic issuing: while RCI works without a token a failed attempt (older firmware
// without tokens) is repeated rarely; when the router refuses RCI, more often.
const (
	issueRetryLegacy = 24 * time.Hour
	issueRetryDenied = 15 * time.Minute
	issueMinInterval = time.Minute // a manual "issue again" cannot hammer the router
)

// ErrRCIAuth matches every *AuthError: the router refused an RCI request (HTTP 401 or 403).
var ErrRCIAuth = errors.New("роутер отклонил запрос RCI")

// WebAccessTag is the Keenetic user tag that grants the router's web interface: only such a user may manage
// quotas (service.Login) and have a token issued through its web-interface session.
const WebAccessTag = "http"

// errNoWebAccess: the user who logged in has no access to the router's web interface — no token for them.
var errNoWebAccess = errors.New("у пользователя нет доступа к веб-интерфейсу роутера")

// ErrBadToken means the token entered by the owner is malformed or the router does not accept it.
var ErrBadToken = errors.New("токен доступа не подходит")

// AuthError is an RCI request the router refused for lack of a valid access token.
type AuthError struct {
	Code      int  // HTTP status: 401 without a token, 403 with a wrong one
	WithToken bool // the request carried a token
}

func (e *AuthError) Error() string {
	if e.WithToken {
		return fmt.Sprintf("rci: HTTP %d: роутер отклонил токен доступа — «Настройки» → «Доступ к роутеру»", e.Code)
	}
	return fmt.Sprintf("rci: HTTP %d: роутер требует токен доступа — «Настройки» → «Доступ к роутеру»", e.Code)
}

// Is makes errors.Is(err, ErrRCIAuth) true.
func (e *AuthError) Is(target error) bool { return target == ErrRCIAuth }

// AccessMode is how appquota reaches RCI.
type AccessMode string

const (
	AccessUnknown AccessMode = ""       // no request yet
	AccessToken   AccessMode = "token"  // with an access token
	AccessLegacy  AccessMode = "legacy" // without authentication (obsolete loopback access)
	AccessDenied  AccessMode = "denied" // the router refuses the requests
)

// Access is the state of RCI access, for the status page. It never contains the token itself.
type Access struct {
	Mode     AccessMode `json:"mode"`
	TokenID  int        `json:"token_id,omitempty"` // id on the router, 0 = unknown (entered by the owner)
	Own      bool       `json:"own,omitempty"`      // the token was issued by appquota
	Since    time.Time  `json:"since,omitzero"`     // when the mode last changed
	IssuedAt time.Time  `json:"issued_at,omitzero"` // last token issued by appquota in this run
	Error    string     `json:"error,omitempty"`    // last failure to issue or use a token
}

// Token is an RCI access token as kept in the token file.
type Token struct {
	ID    int    `json:"id,omitempty"`
	Value string `json:"value"`
	Own   bool   `json:"own,omitempty"` // issued by appquota (user-data TokenLabel): replaced and revoked by it
}

// tokenRe is what a token may look like: it goes into an HTTP header, so no spaces or control characters.
// Observed tokens are 56 characters of [A-Za-z0-9].
var tokenRe = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{16,512}$`)

// ValidToken reports whether s looks like an access token.
func ValidToken(s string) bool { return tokenRe.MatchString(s) }

// Tokens keeps the RCI access token of an RCI client: loads it from a file, issues a new one when there is
// none or the router rejects it, and revokes appquota's tokens on uninstall. The zero value (no file, no
// issuer) only tracks the access mode.
type Tokens struct {
	Path string // token file (mode 0600); "" = memory only
	// CLI runs a command of the router's CLI and returns its answer (NdmcCLI on the router). It issues tokens
	// automatically and deletes a fresh token that did not work; nil = no automatic issuing.
	CLI func(ctx context.Context, command string) (string, error)
	Now func() time.Time
	Log func(format string, args ...any)

	mu        sync.Mutex // serializes token changes (issuing may take a while)
	loaded    bool
	tok       Token
	lastIssue time.Time
	closed    bool // revoked on uninstall: no new tokens

	smu    sync.Mutex // guards access: Access() must not wait for issuing
	access Access
}

func (t *Tokens) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tokens) logf(format string, args ...any) {
	if t.Log != nil {
		t.Log(format, args...)
	}
}

// Access returns the current RCI access state.
func (t *Tokens) Access() Access {
	if t == nil {
		return Access{}
	}
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.access
}

func (t *Tokens) setAccess(f func(a *Access)) {
	t.smu.Lock()
	defer t.smu.Unlock()
	f(&t.access)
}

// setMode records the mode a request ended with and logs changes.
func (t *Tokens) setMode(mode AccessMode, tok Token) {
	if t == nil {
		return
	}
	t.smu.Lock()
	prev := t.access.Mode
	if prev != mode {
		t.access.Since = t.now()
	}
	t.access.Mode = mode
	if mode == AccessToken {
		t.access.TokenID, t.access.Own = tok.ID, tok.Own
	}
	t.smu.Unlock()
	if prev == mode {
		return
	}
	switch mode {
	case AccessToken:
		t.logf("доступ к RCI: по токену доступа")
	case AccessLegacy:
		t.logf("доступ к RCI: без авторизации — прошивка помечает такой доступ устаревшим, нужен токен доступа")
	case AccessDenied:
		t.logf("доступ к RCI: роутер отклоняет запросы — нужен токен доступа («Настройки» → «Доступ к роутеру»)")
	}
}

func (t *Tokens) setError(msg string) {
	t.setAccess(func(a *Access) { a.Error = msg })
}

// loadLocked reads the token file once. A file with just the token (written by hand) is accepted too.
func (t *Tokens) loadLocked() {
	if t.loaded {
		return
	}
	t.loaded = true
	if t.Path == "" {
		return
	}
	raw, err := os.ReadFile(t.Path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.logf("токен доступа RCI: %v", err)
		return
	}
	var tok Token
	if s := strings.TrimSpace(string(raw)); strings.HasPrefix(s, "{") {
		if err := json.Unmarshal([]byte(s), &tok); err != nil {
			t.logf("токен доступа RCI: файл %s повреждён: %v", t.Path, err)
			return
		}
	} else {
		tok = Token{Value: s}
	}
	if !ValidToken(tok.Value) {
		t.logf("токен доступа RCI: в файле %s не токен — файл не используется", t.Path)
		return
	}
	t.tok = tok
}

func (t *Tokens) saveLocked(tok Token) error {
	if t.Path == "" {
		return nil
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	return writeFileAtomic(t.Path, append(raw, '\n'), 0o600)
}

// current returns the token to send ("" = none). Without a token it first tries to issue one (rate-limited):
// the router asks to move off unauthenticated access.
func (t *Tokens) current(ctx context.Context, c *RCI) Token {
	if t == nil {
		return Token{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loadLocked()
	if t.tok.Value == "" && t.issueDueLocked(issueRetryLegacy) {
		t.issueLocked(ctx, c)
	}
	return t.tok
}

// rejected is called after the router refused a request sent with failed ("" = without a token). It returns
// the token to retry with and whether a retry makes sense.
func (t *Tokens) rejected(ctx context.Context, c *RCI, failed Token) (Token, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok.Value != failed.Value {
		return t.tok, true // another request already replaced it
	}
	if failed.Value != "" {
		// the router forgot or deleted the token: never send it again in this run (the file stays until a new
		// token replaces it, the next start tries it once more)
		t.tok = Token{}
		t.setError(fmt.Sprintf("роутер отклонил токен доступа (id %d)", failed.ID))
		t.logf("токен доступа RCI (id %d) отклонён роутером", failed.ID)
	}
	if t.issueDueLocked(issueRetryDenied) {
		t.issueLocked(ctx, c) // an error is in Access; a token it adopted (also one not saved) is used
		if t.tok.Value != "" {
			return t.tok, true
		}
	}
	// a rejected token: the obsolete access without a token may still work
	return Token{}, failed.Value != ""
}

func (t *Tokens) issueDueLocked(every time.Duration) bool {
	if t.closed || t.CLI == nil {
		return false
	}
	return t.lastIssue.IsZero() || t.now().Sub(t.lastIssue) >= every
}

// issueLocked issues a token through the router's CLI and adopts it.
func (t *Tokens) issueLocked(ctx context.Context, c *RCI) error {
	t.lastIssue = t.now()
	if t.CLI == nil {
		return errors.New("автоматический выпуск токена недоступен")
	}
	out, err := t.CLI(ctx, "authentication token generate "+TokenLabel)
	tok, perr := parseNdmcToken(out)
	if perr != nil {
		if err != nil {
			perr = fmt.Errorf("%w (%v)", perr, err)
		}
		t.setError("выпуск токена доступа: " + perr.Error())
		t.logf("токен доступа RCI: выпуск не удался: %v", perr)
		return perr
	}
	tok.Own = true
	return t.adoptLocked(ctx, c, tok)
}

// discardLocked deletes a token appquota has just issued that it will not use: otherwise every failed attempt
// would leave one more admin token on the router. The token itself may be refused, so the CLI goes next.
func (t *Tokens) discardLocked(ctx context.Context, c *RCI, tok Token) {
	if tok.ID == 0 {
		return
	}
	err := c.deleteTokens(ctx, tok, []int{tok.ID})
	if err != nil && t.CLI != nil {
		var out string
		out, err = t.CLI(ctx, fmt.Sprintf("authentication token delete %d", tok.ID))
		if err == nil && !strings.Contains(strings.ToLower(out), "removed") {
			err = fmt.Errorf("ndmc: %s", firstLine(out))
		}
	}
	if err != nil {
		t.logf("токен доступа RCI (id %d): не удалён после неудачной проверки: %v", tok.ID, err)
	}
}

// adoptLocked checks a new token with a request, deletes appquota's other tokens on the router and keeps it.
func (t *Tokens) adoptLocked(ctx context.Context, c *RCI, tok Token) error {
	if !ValidToken(tok.Value) {
		err := errors.New("роутер выдал токен неожиданного вида")
		t.setError(err.Error())
		return err
	}
	list, err := c.listTokens(ctx, tok)
	if err != nil {
		t.setError("новый токен доступа не работает: " + err.Error())
		t.logf("токен доступа RCI (id %d): проверка не прошла: %v", tok.ID, err)
		if tok.Own {
			t.discardLocked(ctx, c, tok)
		}
		return err
	}
	// The file is written before appquota's previous tokens go: otherwise a restart would find no working token in
	// it. Unsaved, the token is still used in this run (the previous ones stay; the next start, finding the old
	// token refused, issues a new one and deletes the rest) and the failure is reported.
	if err := t.saveLocked(tok); err != nil {
		err = fmt.Errorf("токен доступа действует, но не сохранён в %s — после перезапуска понадобится новый: %w", t.Path, err)
		t.tok = tok
		t.setError(err.Error())
		t.logf("токен доступа RCI (id %d): %v", tok.ID, err)
		return err
	}
	if tok.Own {
		var stale []int
		for _, e := range list {
			if e.Label == TokenLabel && e.ID != tok.ID {
				stale = append(stale, e.ID)
			}
		}
		if err := c.deleteTokens(ctx, tok, stale); err != nil {
			t.logf("токен доступа RCI: прежние токены appquota не удалены: %v", err)
		}
	}
	t.tok = tok
	t.setAccess(func(a *Access) {
		a.Error = ""
		if tok.Own {
			a.IssuedAt = t.now()
		}
	})
	if tok.Own {
		t.logf("выпущен токен доступа RCI (id %d)", tok.ID)
	} else {
		t.logf("задан токен доступа RCI")
	}
	return nil
}

// wantsSessionIssue reports whether a token should be issued through a web-interface session after a
// successful login: the router refuses RCI and there is no working token.
func (t *Tokens) wantsSessionIssue() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	closed, has := t.closed, t.tok.Value != ""
	t.mu.Unlock()
	return !closed && !has && t.Access().Mode == AccessDenied
}

// ndmcOutRe picks "id: N" and "value: X" out of the ndmc answer (which may carry terminal escapes).
var (
	ndmcIDRe    = regexp.MustCompile(`(?m)^\s*id:\s*(\d+)\s*$`)
	ndmcValueRe = regexp.MustCompile(`(?m)^\s*value:\s*(\S+)\s*$`)
	ansiRe      = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
)

// firstLine is the first line of a CLI answer, for error messages. An answer carrying a token value is never
// quoted: the error goes to the log and the status.
func firstLine(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	if ndmcValueRe.MatchString(s) || strings.Contains(s, "value:") {
		return "ответ не разобран"
	}
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if line = strings.TrimSpace(line); line == "" {
		return "пустой ответ"
	}
	return line
}

// parseNdmcToken reads the answer of `ndmc -c "authentication token generate <label>"`.
func parseNdmcToken(out string) (Token, error) {
	s := ansiRe.ReplaceAllString(out, "")
	id, val := ndmcIDRe.FindStringSubmatch(s), ndmcValueRe.FindStringSubmatch(s)
	if id == nil || val == nil {
		// the answer is an error message, not a token: show its first line (firstLine keeps a token out)
		return Token{}, fmt.Errorf("ndmc: %s", firstLine(s))
	}
	n, err := strconv.Atoi(id[1])
	if err != nil {
		return Token{}, fmt.Errorf("ndmc: id %q: %w", id[1], err)
	}
	return Token{ID: n, Value: val[1]}, nil
}

// NdmcCLI runs commands with the router's CLI client bin (DefaultNdmc on the router), for Tokens.CLI.
func NdmcCLI(bin string) func(ctx context.Context, command string) (string, error) {
	return func(ctx context.Context, command string) (string, error) {
		if _, err := os.Stat(bin); err != nil {
			return "", fmt.Errorf("нет %s: %w", bin, err)
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "-c", command).CombinedOutput()
		return string(out), err
	}
}

// --- RCI requests about tokens -----------------------------------------------------------------------------

// post sends a raw RCI batch to endpoint with the token (if any), without any token handling.
func (c *RCI) post(ctx context.Context, cl *http.Client, endpoint string, body []byte, tok string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("rci: new request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set(TokenHeader, tok)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rci: %w", err)
	}
	return resp, nil
}

// direct runs a batch with exactly this token: no issuing, no retries (token management itself).
func (c *RCI) direct(ctx context.Context, cl *http.Client, endpoint string, tok string, cmds []any) ([]json.RawMessage, error) {
	body, err := json.Marshal(cmds)
	if err != nil {
		return nil, fmt.Errorf("rci: encode request: %w", err)
	}
	resp, err := c.post(ctx, cl, endpoint, body, tok)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if isAuthStatus(resp.StatusCode) {
		return nil, &AuthError{Code: resp.StatusCode, WithToken: tok != ""}
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, fmt.Errorf("rci: HTTP %d: %s", resp.StatusCode, raw)
	}
	var out []json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("rci: decode response: %w", err)
	}
	if len(out) != len(cmds) {
		return nil, fmt.Errorf("rci: got %d answers for %d commands", len(out), len(cmds))
	}
	return out, nil
}

func isAuthStatus(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden
}

// tokenEntry is a token as "show authentication token" lists it (no value).
type tokenEntry struct {
	ID        int    `json:"id"`
	Label     string `json:"user-data"`
	User      string `json:"user"`
	Truncated string `json:"truncated-value"`
}

func (c *RCI) listTokens(ctx context.Context, tok Token) ([]tokenEntry, error) {
	ans, err := c.direct(ctx, c.Client, c.Endpoint, tok.Value, []any{show(nil, "authentication", "token")})
	if err != nil {
		return nil, err
	}
	var a struct {
		Show struct {
			Authentication struct {
				Token json.RawMessage `json:"token"`
			} `json:"authentication"`
		} `json:"show"`
	}
	if err := json.Unmarshal(ans[0], &a); err != nil {
		return nil, fmt.Errorf("rci: tokens: %w", err)
	}
	return parseTokenList(a.Show.Authentication.Token)
}

// parseTokenList reads {"2": {...}, "3": {...}, "status": [...]}: entries keyed by id.
func parseTokenList(raw json.RawMessage) ([]tokenEntry, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("rci: tokens: %w", err)
	}
	if st, ok := m["status"]; ok {
		var ss []status
		if json.Unmarshal(st, &ss) == nil {
			if e := firstError(ss); e != nil {
				return nil, fmt.Errorf("%s: %s", e.Ident, e.Message)
			}
		}
	}
	var out []tokenEntry
	for k, v := range m {
		if _, err := strconv.Atoi(k); err != nil {
			continue
		}
		var e tokenEntry
		if err := json.Unmarshal(v, &e); err != nil {
			return nil, fmt.Errorf("rci: token %s: %w", k, err)
		}
		out = append(out, e)
	}
	return out, nil
}

// deleteTokens deletes tokens by id; the token used for the request (if listed) goes last.
func (c *RCI) deleteTokens(ctx context.Context, with Token, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	cmds := make([]any, 0, len(ids))
	var self []any
	for _, id := range ids {
		cmd := map[string]any{"parse": fmt.Sprintf("authentication token delete %d", id)}
		if id == with.ID && with.ID != 0 {
			self = append(self, cmd)
			continue
		}
		cmds = append(cmds, cmd)
	}
	cmds = append(cmds, self...)
	ans, err := c.direct(ctx, c.Client, c.Endpoint, with.Value, cmds)
	if err != nil {
		return err
	}
	var errs []string
	for i, raw := range ans {
		if r := parseExec(fmt.Sprint(cmds[i]), raw); r.Err != nil {
			errs = append(errs, r.Err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// issueViaSession issues a token with the session of the router's web interface that a successful login left
// in cl (the cookie jar), through RCI of the web interface (base URL of /auth, path /rci/).
//
// Only a user with access to the router's web interface (tag WebAccessTag) issues one: the same rule as the
// login to appquota, checked here because RCI on the loopback (UserTags) is what does not work.
func issueViaSession(ctx context.Context, cl *http.Client, authEndpoint, login string) (Token, error) {
	endpoint, err := siblingURL(authEndpoint, "/rci/")
	if err != nil {
		return Token{}, err
	}
	c := &RCI{}
	run := func(ctx context.Context, cmds []any) ([]json.RawMessage, error) {
		return c.direct(ctx, cl, endpoint, "", cmds)
	}
	tags, err := queryUserTags(ctx, run, login)
	if err != nil {
		return Token{}, fmt.Errorf("права пользователя: %w", err)
	}
	if !slices.Contains(tags, WebAccessTag) {
		return Token{}, errNoWebAccess
	}
	ans, err := c.direct(ctx, cl, endpoint, "", []any{map[string]any{"parse": "authentication token generate " + TokenLabel}})
	if err != nil {
		return Token{}, err
	}
	var a struct {
		Parse struct {
			ID     int      `json:"id"`
			Value  string   `json:"value"`
			Status []status `json:"status"`
		} `json:"parse"`
	}
	if err := json.Unmarshal(ans[0], &a); err != nil {
		return Token{}, fmt.Errorf("rci: token: %w", err)
	}
	if e := firstError(a.Parse.Status); e != nil {
		return Token{}, fmt.Errorf("%s: %s", e.Ident, e.Message)
	}
	if a.Parse.Value == "" {
		return Token{}, errors.New("роутер не выдал токен")
	}
	return Token{ID: a.Parse.ID, Value: a.Parse.Value, Own: true}, nil
}

// --- Router methods ------------------------------------------------------------------------------------------

// Access implements Router.
func (c *RCI) Access() Access { return c.Tokens.Access() }

// PrepareAccess loads the token and issues one when there is none, before the first request: issuing takes
// seconds on a busy router and would otherwise eat into that request's timeout.
func (c *RCI) PrepareAccess(ctx context.Context) {
	c.Tokens.current(ctx, c)
}

// SetAccessToken implements Router: value "" issues a new token automatically, otherwise the owner's token is
// checked with a request and kept. appquota's previous tokens are deleted on the router.
func (c *RCI) SetAccessToken(ctx context.Context, value string) error {
	t := c.Tokens
	if t == nil {
		return errors.New("токены доступа не поддерживаются")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loadLocked()
	if t.closed {
		return errors.New("appquota удаляется: токены доступа больше не выпускаются")
	}
	old := t.tok
	if value == "" {
		if !t.lastIssue.IsZero() && t.now().Sub(t.lastIssue) < issueMinInterval {
			return errors.New("токен только что выпускался — повторите через минуту")
		}
		if err := t.issueLocked(ctx, c); err != nil {
			return err
		}
	} else {
		value = strings.TrimSpace(value)
		if !ValidToken(value) {
			return fmt.Errorf("%w: это не похоже на токен — латинские буквы и цифры без пробелов, от 16 символов", ErrBadToken)
		}
		if value == old.Value {
			// the token in use entered again: only checked, it stays as it is (an own token is not deleted)
			if _, err := c.listTokens(ctx, old); err != nil {
				if errors.Is(err, ErrRCIAuth) {
					return fmt.Errorf("%w: роутер его не принял", ErrBadToken)
				}
				return err
			}
			t.setAccess(func(a *Access) { a.Error = "" })
			t.setMode(AccessToken, t.tok)
			return nil
		}
		tok := Token{Value: value}
		if err := t.adoptLocked(ctx, c, tok); err != nil {
			if errors.Is(err, ErrRCIAuth) {
				return fmt.Errorf("%w: роутер его не принял", ErrBadToken)
			}
			return err
		}
		// appquota's own token is no longer used: delete it on the router
		if old.Own && old.ID != 0 {
			if err := c.deleteTokens(ctx, tok, []int{old.ID}); err != nil {
				t.logf("токен доступа RCI: прежний токен appquota (id %d) не удалён: %v", old.ID, err)
			}
		}
	}
	t.setMode(AccessToken, t.tok)
	return nil
}

// RevokeAccessToken implements Router: deletes the tokens appquota issued (user-data TokenLabel) and the token
// file, and issues no new ones from now on. A token entered by the owner is forgotten, not deleted.
// When the router could not be asked, nothing is forgotten: the token (admin rights) stays valid on the router, so
// the file is kept for a retry.
func (c *RCI) RevokeAccessToken(ctx context.Context) error {
	t := c.Tokens
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loadLocked()
	cur := t.tok
	list, err := c.listTokens(ctx, cur) // direct requests: no token is issued meanwhile
	if err != nil && cur.Value != "" {
		list, err = c.listTokens(ctx, Token{}) // the token may be gone already: try the obsolete access
		cur = Token{}
	}
	if err != nil {
		return fmt.Errorf("список токенов доступа: %w", err)
	}
	var ids []int
	for _, e := range list {
		if e.Label == TokenLabel {
			ids = append(ids, e.ID)
		}
	}
	if err := c.deleteTokens(ctx, cur, ids); err != nil {
		return fmt.Errorf("удаление токенов доступа: %w", err)
	}
	if len(ids) > 0 {
		t.logf("токены доступа appquota удалены на роутере (%d)", len(ids))
	}
	t.closed = true
	t.tok = Token{}
	if t.Path != "" {
		if err := os.Remove(t.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("файл токена: %w", err)
		}
	}
	return nil
}

// siblingURL replaces the path of u.
func siblingURL(u, path string) (string, error) {
	i := strings.Index(u, "://")
	if i < 0 {
		return "", fmt.Errorf("адрес %q", u)
	}
	rest := u[i+3:]
	if j := strings.IndexByte(rest, '/'); j >= 0 {
		rest = rest[:j]
	}
	return u[:i+3] + rest + path, nil
}

// writeFileAtomic writes a file through a temp file and rename (store.WriteFileAtomic; router cannot import
// store).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %w", path, err)
	}
	return nil
}
