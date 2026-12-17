package router

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/crypto/argon2"
)

// DefaultAuthEndpoint is the login endpoint of the router's web interface (port 80). Unlike RCI on port 79,
// it checks the password of a Keenetic user. While remote access to the web interface is closed or HTTPS-only
// (ip http security-level private / public ssl), the router answers 403 here: see RCI.AuthFallback.
const DefaultAuthEndpoint = "http://127.0.0.1/auth"

// noChallengeError means the endpoint did not ask for a password, so it cannot check one.
type noChallengeError struct {
	status   int
	endpoint string
}

func (e *noChallengeError) Error() string {
	return fmt.Sprintf("auth: роутер не выдал запрос пароля (HTTP %d) на %s — проверить пароль нельзя", e.status, e.endpoint)
}

// ErrBadCredentials means the router rejected the login or password.
var ErrBadCredentials = errors.New("неверное имя пользователя или пароль")

// Authenticate checks a Keenetic user's password the way the router's web interface does. GET /auth answers 401
// and names the schemes it accepts in WWW-Authenticate:
//
//   - x-ndw4-interactive (KeeneticOS 5): a SCRAM-like exchange — Argon2id of the password, HMAC-SHA3-512 proofs,
//     and the server proves it knows the password too. Passwords set on KeeneticOS 5 can be checked only this way.
//   - x-ndw2-interactive: POST sha256(challenge + md5(login:realm:password)). For passwords stored by older
//     firmware; tried when ndw4 is not offered or does not accept the password, as the web interface does.
//
// The challenges are bound to a session cookie. A GET that is not 401 with a known scheme is an error, never
// a success: an endpoint that does not ask for a password must not let everybody in.
func (c *RCI) Authenticate(ctx context.Context, login, password string) error {
	endpoint := c.AuthEndpoint
	if endpoint == "" {
		endpoint = DefaultAuthEndpoint
	}
	a, err := newAuthClient(c.Client, endpoint)
	if err != nil {
		return err
	}
	err = a.check(ctx, login, password)
	var refused *noChallengeError
	if errors.As(err, &refused) && refused.status == http.StatusForbidden && c.AuthFallback != nil {
		if fallback := c.AuthFallback(); fallback != "" {
			if a, err = newAuthClient(c.Client, fallback); err != nil {
				return err
			}
			a.cl.Transport = loopbackTransport()
			err = a.check(ctx, login, password)
		}
	}
	if err != nil {
		return err
	}
	// the router refuses RCI and automatic issuing failed: the session of this login can issue a token
	if c.Tokens.wantsSessionIssue() {
		c.issueBySession(ctx, a, login)
	}
	return nil
}

// loopbackTransport connects from 127.0.0.1 to the router's own home-network address. The router decides on
// access by the destination address, but its lockout policy counts failed logins by the source: from the
// home-network address a few wrong passwords could make the router block itself.
func loopbackTransport() *http.Transport {
	d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}}
	return &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true}
}

// issueBySession issues an RCI access token through the web-interface session of a successful login and
// keeps it. Failures are logged: the login itself succeeded.
func (c *RCI) issueBySession(ctx context.Context, a *authClient, login string) {
	t := c.Tokens
	tok, err := issueViaSession(ctx, a.cl, a.endpoint, login)
	if errors.Is(err, errNoWebAccess) {
		return // the login is refused next (service.Login), with its own message
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err == nil {
		err = t.adoptLocked(ctx, c, tok)
	}
	if err != nil {
		t.setError("выпуск токена доступа при входе: " + err.Error())
		t.logf("токен доступа RCI: выпуск при входе не удался: %v", err)
	}
}

// check runs the password exchange of the router's web interface; the session cookie stays in a.cl.
func (a *authClient) check(ctx context.Context, login, password string) error {
	endpoint := a.endpoint
	offer, err := a.offer(ctx)
	if err != nil {
		return err
	}
	if offer.ndw4 != "" {
		err := a.ndw4(ctx, offer.ndw4, login, password)
		if !errors.Is(err, ErrBadCredentials) || offer.realm == "" {
			return err
		}
		// a password stored by older firmware has no ndw4 verifier: try the old scheme with a fresh challenge
		if offer, err = a.offer(ctx); err != nil {
			return err
		}
	}
	if offer.realm == "" || offer.challenge == "" {
		return fmt.Errorf("auth: роутер не предложил известной схемы входа на %s — проверить пароль нельзя", endpoint)
	}
	return a.ndw2(ctx, offer, login, password)
}

type authClient struct {
	cl       *http.Client
	endpoint string // full URL of /auth
}

func newAuthClient(base *http.Client, endpoint string) (*authClient, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	return &authClient{endpoint: endpoint, cl: &http.Client{
		Timeout: base.Timeout, Transport: base.Transport, Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type authOffer struct {
	ndw4             string // ndw4 endpoint path ("" = not offered)
	realm, challenge string // ndw2
}

var (
	ndw4Re     = regexp.MustCompile(`(?i)x-ndw4-interactive\b.*?\bendpoint\s*=\s*"([^"]*)"`)
	ndw4PathRe = regexp.MustCompile(`^/[A-Za-z0-9._~\-/]*$`) // a path on the same server, as the web interface requires
)

// offer asks GET /auth which schemes the router accepts now.
func (a *authClient) offer(ctx context.Context) (authOffer, error) {
	resp, err := a.do(ctx, http.MethodGet, a.endpoint, nil)
	if err != nil {
		return authOffer{}, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return authOffer{}, &noChallengeError{resp.StatusCode, a.endpoint}
	}
	var o authOffer
	if resp.ndw4Offered {
		o.ndw4 = "/auth"
		if m := ndw4Re.FindStringSubmatch(resp.authenticate); m != nil {
			if !ndw4PathRe.MatchString(m[1]) || strings.HasPrefix(m[1], "//") {
				return authOffer{}, fmt.Errorf("auth: недопустимый адрес входа %q", m[1])
			}
			o.ndw4 = m[1]
		}
	}
	o.realm, o.challenge = resp.header.Get("X-NDM-Realm"), resp.header.Get("X-NDM-Challenge")
	if o.ndw4 == "" && (o.realm == "" || o.challenge == "") {
		return authOffer{}, &noChallengeError{resp.StatusCode, a.endpoint}
	}
	return o, nil
}

type authResp struct {
	StatusCode   int
	header       http.Header
	authenticate string // all WWW-Authenticate values, joined
	ndw4Offered  bool
}

// data decodes the X-NDM-Data header (base64 JSON) into v.
func (r authResp) data(v any) error {
	raw, err := base64.StdEncoding.DecodeString(r.header.Get("X-NDM-Data"))
	if err != nil {
		return fmt.Errorf("auth: X-NDM-Data: %w", err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("auth: X-NDM-Data: %w", err)
	}
	return nil
}

func (a *authClient) do(ctx context.Context, method, target string, body any) (authResp, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return authResp{}, fmt.Errorf("auth: encode request: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return authResp{}, fmt.Errorf("auth: new request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.cl.Do(req)
	if err != nil {
		return authResp{}, fmt.Errorf("auth: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	auth := strings.Join(resp.Header.Values("WWW-Authenticate"), ", ")
	return authResp{StatusCode: resp.StatusCode, header: resp.Header, authenticate: auth,
		ndw4Offered: strings.Contains(strings.ToLower(auth), "x-ndw4-interactive")}, nil
}

func (a *authClient) ndw2(ctx context.Context, o authOffer, login, password string) error {
	sum := md5.Sum([]byte(login + ":" + o.realm + ":" + password))
	h := sha256.Sum256([]byte(o.challenge + hex.EncodeToString(sum[:])))
	resp, err := a.do(ctx, http.MethodPost, a.endpoint, map[string]string{"login": login, "password": hex.EncodeToString(h[:])})
	if err != nil {
		return err
	}
	return finalStatus(resp.StatusCode)
}

func finalStatus(code int) error {
	switch code {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrBadCredentials
	default:
		return fmt.Errorf("auth: роутер ответил HTTP %d", code)
	}
}

// Argon2id limits for ndw4: the router asks for 2 passes over 8 KiB. A larger request is refused rather than
// allowed to exhaust the memory of a 128 MB router.
const (
	ndw4MaxIter    = 16
	ndw4MaxMemKiB  = 1024
	ndw4ClientKey  = "NDW4 Interactive Client Key"
	ndw4ServerKey  = "NDW4 Interactive Server Key"
	ndw4NonceBytes = 16
	ndw4SaltBytes  = 16
)

// ndw4 runs the x-ndw4-interactive exchange (reconstructed from the KeeneticOS 5 web interface):
//
//  1. POST {login, nonce: N1}                → 401, X-NDM-Data {salt, nonce: N2, iter, memcost}
//  2. key = Argon2id(password, salt, iter, memcost KiB, 1 lane, 64 bytes)
//     ck = HMAC(key, client label), sk = HMAC(key, server label), stored = SHA3-512(ck)   (HMAC = HMAC-SHA3-512)
//     msg = "login1=L,nonce1=N1;iter2=I,memcost2=M,nonce2=N2,salt2=S;login3=L,nonce3=N2"
//     POST {login, nonce: N2, proof: ck ⊕ HMAC(stored, msg)} → 401, X-NDM-Data {signature}
//  3. signature must equal HMAC(sk, msg), otherwise the server does not know this password (wrong password or
//     no such user — both look the same)
//     POST {login, nonce: N2, signature-proof: ck ⊕ HMAC(stored, msg + ";signature4=" + signature)} → 200
func (a *authClient) ndw4(ctx context.Context, path, login, password string) error {
	u, err := url.Parse(a.endpoint)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	u.Path, u.RawQuery = path, ""
	target := u.String()
	n1 := make([]byte, ndw4NonceBytes)
	if _, err := rand.Read(n1); err != nil {
		return fmt.Errorf("auth: nonce: %w", err)
	}
	n1b := base64.StdEncoding.EncodeToString(n1)

	resp, err := a.do(ctx, http.MethodPost, target, map[string]string{"login": login, "nonce": n1b})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("auth: ndw4, шаг 1: роутер ответил HTTP %d", resp.StatusCode)
	}
	var p1 struct {
		Salt    string `json:"salt"`
		Nonce   string `json:"nonce"`
		Iter    uint32 `json:"iter"`
		Memcost uint32 `json:"memcost"`
	}
	if err := resp.data(&p1); err != nil {
		return err
	}
	salt, err := base64.StdEncoding.DecodeString(p1.Salt)
	if err != nil || len(salt) != ndw4SaltBytes || p1.Nonce == "" {
		return errors.New("auth: ndw4, шаг 1: некорректный ответ роутера")
	}
	if p1.Iter < 1 || p1.Iter > ndw4MaxIter || p1.Memcost < 8 || p1.Memcost > ndw4MaxMemKiB {
		return fmt.Errorf("auth: ndw4: неожиданные параметры Argon2id (iter=%d, memcost=%d)", p1.Iter, p1.Memcost)
	}

	key := argon2.IDKey([]byte(password), salt, p1.Iter, p1.Memcost, 1, 64)
	ck, sk := hmacSHA3(key, ndw4ClientKey), hmacSHA3(key, ndw4ServerKey)
	stored := sha3.Sum512(ck)
	msg := fmt.Sprintf("login1=%s,nonce1=%s;iter2=%d,memcost2=%d,nonce2=%s,salt2=%s;login3=%s,nonce3=%s",
		login, n1b, p1.Iter, p1.Memcost, p1.Nonce, p1.Salt, login, p1.Nonce)

	resp, err = a.do(ctx, http.MethodPost, target, map[string]string{
		"login": login, "nonce": p1.Nonce, "proof": base64.StdEncoding.EncodeToString(xorBytes(ck, hmacSHA3(stored[:], msg))),
	})
	if err != nil {
		return err
	}
	// the server's signature comes with 401; any other answer is no login: success is only the answer to phase 3,
	// after the signature proved that the server knows this password
	switch resp.StatusCode {
	case http.StatusUnauthorized:
	case http.StatusForbidden:
		return ErrBadCredentials
	default:
		return fmt.Errorf("auth: ndw4, шаг 2: роутер ответил HTTP %d", resp.StatusCode)
	}
	var p2 struct {
		Signature string `json:"signature"`
	}
	if err := resp.data(&p2); err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(p2.Signature)
	if err != nil || !hmac.Equal(sig, hmacSHA3(sk, msg)) {
		return ErrBadCredentials
	}

	resp, err = a.do(ctx, http.MethodPost, target, map[string]string{
		"login": login, "nonce": p1.Nonce,
		"signature-proof": base64.StdEncoding.EncodeToString(xorBytes(ck, hmacSHA3(stored[:], msg+";signature4="+p2.Signature))),
	})
	if err != nil {
		return err
	}
	return finalStatus(resp.StatusCode)
}

func hmacSHA3(key []byte, msg string) []byte {
	m := hmac.New(func() hash.Hash { return sha3.New512() }, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func xorBytes(a, b []byte) []byte {
	out := make([]byte, len(a))
	for i := range a {
		out[i] = a[i] ^ b[i]
	}
	return out
}
