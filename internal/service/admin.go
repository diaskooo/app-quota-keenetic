package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

// Catalog cache tuning: the classifier catalog is ~3700 items (~0.5 MB in memory; reading it from the router
// takes seconds). It stays loaded: the poll cycle loads it after start and refreshes it once per catalogTTL,
// so searches and chart names never wait for the router.
const (
	catalogTTL   = 24 * time.Hour
	catalogRetry = 10 * time.Minute // after a failed load
	seenRecent   = 24 * time.Hour
)

// ErrConflict means the config changed since the client read it.
var ErrConflict = errors.New("конфигурация изменилась с момента загрузки — обновите страницу")

// ConfigError is a config rejected by validation; the message lists every problem.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

type catalogCache struct {
	mu       sync.Mutex
	items    []router.CatalogItem
	appGroup map[int]int // application id -> its group id in items; replaced, never changed
	loaded   time.Time   // of items
	tried    time.Time   // last load attempt
	failing  bool        // the last attempt failed (logged once per failure streak)
}

// pollInterval is the current poll interval (the config can change at runtime).
func (s *Service) pollInterval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Duration(s.cfg.PollIntervalSec) * time.Second
}

func revision(c *store.Config) (string, []byte) {
	raw, _ := json.Marshal(c) // a validated Config always marshals
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8]), raw
}

// Config returns a copy of the active config and its revision (for optimistic concurrency).
func (s *Service) Config() (*store.Config, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rev, raw := revision(s.cfg)
	var c store.Config
	_ = json.Unmarshal(raw, &c)
	c.FillGroups(s.groupOf()) // lets the page drop an application when its category is added
	return &c, rev
}

// UpdateConfig validates raw, writes it to the config file and makes it active. ifRevision must be the revision
// the client edited (empty = no check). "listen" can only be changed in the file (the server is already bound);
// a new "lan_listen" is bound first, and the change is rejected when the address cannot be served.
func (s *Service) UpdateConfig(raw []byte, ifRevision string) (string, error) {
	c, err := store.ParseConfig(raw)
	if err != nil {
		return "", &ConfigError{err}
	}
	if c.FillGroups(s.groupOf()) {
		if err := c.Validate(); err != nil {
			return "", &ConfigError{fmt.Errorf("конфигурация не принята:\n%w", err)}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rev, _ := revision(s.cfg); ifRevision != "" && ifRevision != rev {
		return "", ErrConflict
	}
	if c.Listen != s.cfg.Listen {
		return "", &ConfigError{fmt.Errorf("listen: меняется только в файле конфигурации (сейчас %s)", s.cfg.Listen)}
	}
	if s.paths.Config == "" {
		return "", errors.New("путь к файлу конфигурации не задан")
	}
	lanChanged := lanValue(c.LANListen) != lanValue(s.cfg.LANListen)
	if lanChanged {
		if s.bindLAN == nil {
			return "", &ConfigError{fmt.Errorf("lan_listen: меняется только в файле конфигурации (сейчас %q)", s.cfg.LANListen)}
		}
		if err := s.serveLANLocked(c.LANListen); err != nil {
			return "", &ConfigError{fmt.Errorf("lan_listen: %w", err)}
		}
	}
	if err := store.SaveConfig(s.paths.Config, c); err != nil {
		if lanChanged {
			s.serveLANLocked(s.cfg.LANListen) // back to what the file still says
		}
		return "", fmt.Errorf("сохранение конфигурации: %w", err)
	}
	if !lanChanged && c.LANListen != store.LANOff && s.status.LAN.Error != "" && s.bindLAN != nil {
		s.retryLANLocked(c.LANListen) // the address failed earlier (e.g. at boot): try again, never block the save
	}
	s.cfg = c
	s.log.Printf("конфигурация обновлена через веб-интерфейс: %d групп, %d правил", len(c.Groups), len(c.Rules))
	s.status.Events = appendEvent(s.status.Events, s.now(), "Настройки изменены.")
	s.updateStatusLocked(s.now())
	rev, _ := revision(c)
	return rev, nil
}

// LANAddr is an IPv4 address of the router on a local network: a choice for "lan_listen".
type LANAddr struct {
	IP        string `json:"ip"`
	Interface string `json:"interface"`
}

// LANAddrs lists the router's addresses the page can be served on.
func (s *Service) LANAddrs() ([]LANAddr, error) {
	if s.lanAddrs == nil {
		return []LANAddr{}, nil
	}
	return s.lanAddrs()
}

// StartLAN serves the page on the configured home-network address. A failure does not stop the service:
// quotas keep working, the error is shown in the settings.
func (s *Service) StartLAN() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bindLAN != nil && s.cfg.LANListen != store.LANOff {
		s.retryLANLocked(s.cfg.LANListen)
	}
}

// retryLANLocked serves the configured value, keeping the reason in the status when it fails.
func (s *Service) retryLANLocked(value string) {
	if err := s.serveLANLocked(value); err != nil {
		s.log.Printf("адрес в домашней сети: %v; страница открывается только через KeenDNS", err)
		s.status.LAN.Error = err.Error()
	}
}

// serveLANLocked moves the home-network listener to the configured value (store.LANAuto, store.LANOff or
// "ip:port"). On failure the previous address keeps being served and the status is left as it was.
func (s *Service) serveLANLocked(value string) error {
	addr, err := s.lanTargetLocked(value)
	if err != nil {
		return err
	}
	if addr != "" && s.lanAddrs != nil {
		if err := s.ownAddrLocked(addr); err != nil {
			return err
		}
	}
	if err := s.bindLAN(addr); err != nil {
		return fmt.Errorf("адрес %s недоступен: %w", addr, err)
	}
	if addr != "" {
		s.log.Printf("страница доступна в домашней сети: http://%s", addr)
	} else if s.status.LAN.Addr != "" {
		s.log.Printf("доступ из домашней сети по адресу %s выключен", s.status.LAN.Addr)
	}
	s.status.LAN = LANStatus{Addr: addr}
	return nil
}

// lanValue treats an unset lan_listen as the default.
func lanValue(v string) string {
	if v == "" {
		return store.LANAuto
	}
	return v
}

// lanTargetLocked resolves a lan_listen value to the address to serve ("" = none). "auto" is the router's
// address on the home segment (bridge br0), looked up each time, so a changed router IP is followed.
func (s *Service) lanTargetLocked(value string) (string, error) {
	switch value {
	case store.LANOff:
		return "", nil
	case store.LANAuto, "":
		if s.lanAddrs == nil {
			return "", errors.New("адреса роутера неизвестны")
		}
		addrs, err := s.lanAddrs()
		if err != nil {
			return "", fmt.Errorf("адреса роутера: %w", err)
		}
		for _, a := range addrs {
			if a.Interface == "br0" {
				return net.JoinHostPort(a.IP, strconv.Itoa(store.DefaultLANPort)), nil
			}
		}
		return "", errors.New("не найден адрес роутера в домашней сети (интерфейс br0)")
	}
	return value, nil
}

// ownAddrLocked checks that the address belongs to the router, so a typo gives a clear message.
func (s *Service) ownAddrLocked(addr string) error {
	ip, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("некорректный адрес %q", addr)
	}
	addrs, err := s.lanAddrs()
	if err != nil {
		return fmt.Errorf("адреса роутера: %w", err)
	}
	for _, a := range addrs {
		if a.IP == ip {
			return nil
		}
	}
	return fmt.Errorf("%s — не адрес роутера в локальной сети", ip)
}

// HostInfo is a device for the UI: what the router knows plus what appquota knows about it.
type HostInfo struct {
	router.Host
	Known  bool     `json:"known"`            // listed by the router (a MAC only in the config may be gone)
	Random bool     `json:"random_mac"`       // locally administered MAC: may change, breaking the group
	Groups []string `json:"groups,omitempty"` // config groups containing the host
	// Rules whose applications the router saw on this host in the last 24 h. For a host outside the rule's
	// group this hints that a new device (or a new random MAC) escapes the quota.
	SeenRules []string `json:"seen_rules,omitempty"`
}

// IsRandomMAC reports a locally administered (often randomized) MAC address.
func IsRandomMAC(mac string) bool {
	if len(mac) < 2 {
		return false
	}
	var b byte
	if _, err := fmt.Sscanf(mac[:2], "%02x", &b); err != nil {
		return false
	}
	return b&0x02 != 0
}

// Hosts merges the router's device list with config groups and recent target sightings.
func (s *Service) Hosts(ctx context.Context) ([]HostInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	list, err := s.r.Hosts(ctx)
	if err != nil {
		return nil, fmt.Errorf("список устройств: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	byMAC := map[string]*HostInfo{}
	var order []string
	add := func(h router.Host, known bool) *HostInfo {
		if hi, ok := byMAC[h.MAC]; ok {
			return hi
		}
		hi := &HostInfo{Host: h, Known: known, Random: IsRandomMAC(h.MAC)}
		byMAC[h.MAC] = hi
		order = append(order, h.MAC)
		return hi
	}
	for _, h := range list {
		add(h, true)
	}
	for _, g := range s.cfg.Groups {
		for _, mac := range g.Hosts {
			hi := add(router.Host{MAC: mac}, false)
			hi.Groups = append(hi.Groups, g.ID)
		}
	}
	cutoff := s.now().Add(-seenRecent).Unix()
	for _, r := range s.cfg.Rules {
		if !r.Enabled {
			continue
		}
		for mac, seen := range s.st.Seen {
			for _, t := range r.Targets {
				if ts, ok := seen[targetKey(t.RouterTarget())]; ok && ts >= cutoff {
					hi := add(router.Host{MAC: mac}, false)
					hi.SeenRules = append(hi.SeenRules, r.ID)
					break
				}
			}
		}
	}
	out := make([]HostInfo, 0, len(order))
	for _, mac := range order {
		out = append(out, *byMAC[mac])
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Active != b.Active {
			return a.Active
		}
		if (a.Name == "") != (b.Name == "") {
			return a.Name != ""
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return out, nil
}

// Catalog searches applications and groups by short or long name (case-insensitive). Groups come first,
// then exact short-name matches, then the rest by name. An empty query returns the groups.
func (s *Service) Catalog(ctx context.Context, q string, kind router.TargetKind, limit int) ([]router.CatalogItem, error) {
	items, err := s.catalogItems(ctx)
	if err != nil {
		return nil, err
	}
	q = strings.ToLower(strings.TrimSpace(q))
	var out []router.CatalogItem
	for _, it := range items {
		if !store.ValidShort(it.Short) || (kind != "" && it.Kind != kind) {
			continue // cannot be put into a filter profile command, or not the requested kind
		}
		if q == "" { // categories are listed without a query; applications need one
			if it.Kind == router.KindGroup {
				out = append(out, it)
			}
			continue
		}
		if strings.Contains(strings.ToLower(it.Short), q) || strings.Contains(strings.ToLower(it.Long), q) {
			out = append(out, it)
		}
	}
	rank := func(it router.CatalogItem) int {
		switch {
		case it.Kind == router.KindGroup:
			return 0
		case it.Short == q:
			return 1
		case strings.HasPrefix(it.Short, q):
			return 2
		default:
			return 3
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i]), rank(out[j]); ri != rj {
			return ri < rj
		}
		return out[i].Short < out[j].Short
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// catalogItems returns the cached catalog, loading it only when there is none yet (a request before the first
// poll cycle) and the last attempt is older than catalogRetry. A catalog older than catalogTTL is still served:
// refreshCatalog replaces it. The router is read outside the lock, so the poll cycle never waits for a request.
func (s *Service) catalogItems(ctx context.Context) ([]router.CatalogItem, error) {
	s.cat.mu.Lock()
	if s.cat.items != nil {
		defer s.cat.mu.Unlock()
		return s.cat.items, nil
	}
	now := s.now()
	if !s.cat.tried.IsZero() && now.Sub(s.cat.tried) < catalogRetry {
		s.cat.mu.Unlock()
		return nil, fmt.Errorf("каталог приложений ещё не загружен с роутера, повтор через %v", catalogRetry-now.Sub(s.cat.tried).Round(time.Second))
	}
	s.cat.tried = now
	s.cat.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	items, err := s.r.Catalog(ctx)
	if err != nil || len(items) == 0 {
		return nil, fmt.Errorf("каталог приложений: %w", orEmptyCatalog(err))
	}
	s.cat.mu.Lock()
	defer s.cat.mu.Unlock()
	if s.cat.items == nil {
		s.setCatalogLocked(items, now)
	}
	return s.cat.items, nil
}

// setCatalogLocked replaces the cached catalog (s.cat.mu held).
func (s *Service) setCatalogLocked(items []router.CatalogItem, now time.Time) {
	groups := map[int]int{}
	for _, it := range items {
		if it.Kind == router.KindApplication && it.GroupID > 0 {
			groups[it.ID] = it.GroupID
		}
	}
	s.cat.items, s.cat.appGroup, s.cat.loaded, s.cat.failing = items, groups, now, false
}

// groupOf returns the catalog lookup application id -> group id (0 = unknown; no catalog yet = all unknown).
// Lock order: s.mu may be held, s.cat.mu is taken inside.
func (s *Service) groupOf() func(app int) int {
	s.cat.mu.Lock()
	groups := s.cat.appGroup // replaced as a whole, never changed
	s.cat.mu.Unlock()
	return func(app int) int { return groups[app] }
}

// refreshCatalog keeps the catalog loaded (called from the poll cycle): the first load right after start,
// then once per catalogTTL; a failed attempt is retried after catalogRetry and the old catalog stays.
// The router is read outside the lock, so searches keep using the old catalog meanwhile.
func (s *Service) refreshCatalog(ctx context.Context) {
	s.cat.mu.Lock()
	now := s.now()
	due := (s.cat.items == nil || now.Sub(s.cat.loaded) >= catalogTTL) && now.Sub(s.cat.tried) >= catalogRetry
	if due {
		s.cat.tried = now
	}
	s.cat.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	items, err := s.r.Catalog(ctx)
	s.cat.mu.Lock()
	defer s.cat.mu.Unlock()
	if err != nil || len(items) == 0 {
		if !s.cat.failing {
			s.log.Printf("каталог приложений: %v (повтор через %v)", orEmptyCatalog(err), catalogRetry)
		}
		s.cat.failing = true
		return
	}
	s.setCatalogLocked(items, now)
}

func orEmptyCatalog(err error) error {
	if err != nil {
		return err
	}
	return errors.New("роутер вернул пустой каталог")
}

// History is the daily usage for the UI: closed days from history.json plus today so far.
type History struct {
	Days  []store.DayRecord `json:"days"`
	Today store.DayRecord   `json:"today"`
}

// History returns up to `days` closed days (newest last) and today's live figures.
func (s *Service) History(days int) (History, error) {
	h, err := store.LoadHistory(s.paths.History)
	if err != nil {
		return History{}, err
	}
	if days > 0 && len(h) > days {
		h = h[len(h)-days:]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	date, start, end := usage.Day(s.now(), s.zone)
	today := store.DayRecord{Date: date, Rules: map[string]store.RuleDay{}}
	for _, r := range s.cfg.Rules {
		today.Rules[r.ID] = s.ruleDayLocked(r.ID, start, end)
	}
	if h == nil {
		h = []store.DayRecord{}
	}
	return History{Days: h, Today: today}, nil
}

// ErrNoWebAccess means the password is right, but the Keenetic user may not use the router's web interface
// (no "http" tag) — and so may not manage quotas either: an account made for VPN or file access must not lift limits.
var ErrNoWebAccess = errors.New("у этого пользователя нет доступа к веб-интерфейсу роутера")

// webAccessTag is the Keenetic user tag that grants the router's web interface.
const webAccessTag = router.WebAccessTag

// Login checks a Keenetic user's password on the router (router.ErrBadCredentials when it is wrong) and that
// the user has access to the router's web interface (ErrNoWebAccess). The service does not keep passwords;
// web sessions are issued by the HTTP layer.
func (s *Service) Login(ctx context.Context, login, password string) error {
	// the password exchange and the user's tags are several requests to a router that may answer slowly
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	err := s.r.Authenticate(ctx, login, password)
	switch {
	case errors.Is(err, router.ErrBadCredentials):
		s.log.Printf("неудачная попытка входа: %q", login)
		return err
	case err != nil:
		s.log.Printf("вход: проверка пароля на роутере: %v", err)
		return fmt.Errorf("проверка пароля на роутере: %w", err)
	}
	tags, err := s.r.UserTags(ctx, login)
	if err != nil {
		s.log.Printf("вход: права пользователя %q: %v", login, err)
		return fmt.Errorf("права пользователя на роутере: %w", err)
	}
	if !slices.Contains(tags, webAccessTag) {
		s.log.Printf("вход отклонён: у пользователя %q нет доступа к веб-интерфейсу роутера (тег %s)", login, webAccessTag)
		return ErrNoWebAccess
	}
	s.log.Printf("вход в веб-интерфейс: %s", login)
	return nil
}
