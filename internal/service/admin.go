package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/usage"
)

// Catalog cache tuning: the classifier catalog is ~3700 items; it is loaded on first use and dropped when
// nobody searched for a while, to keep the resident set small.
const (
	catalogTTL  = 24 * time.Hour
	catalogIdle = 15 * time.Minute
	seenRecent  = 24 * time.Hour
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
	loaded   time.Time
	lastUsed time.Time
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
	return &c, rev
}

// UpdateConfig validates raw, writes it to the config file and makes it active. ifRevision must be the revision
// the client edited (empty = no check). "listen" can only be changed in the file (the server is already bound).
func (s *Service) UpdateConfig(raw []byte, ifRevision string) (string, error) {
	c, err := store.ParseConfig(raw)
	if err != nil {
		return "", &ConfigError{err}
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
	if err := store.SaveConfig(s.paths.Config, c); err != nil {
		return "", fmt.Errorf("сохранение конфигурации: %w", err)
	}
	s.cfg = c
	s.log.Printf("конфигурация обновлена через веб-интерфейс: %d групп, %d правил", len(c.Groups), len(c.Rules))
	s.status.Events = appendEvent(s.status.Events, s.now(), "Настройки изменены.")
	s.updateStatusLocked(s.now())
	rev, _ := revision(c)
	return rev, nil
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
func (s *Service) Catalog(ctx context.Context, q string, limit int) ([]router.CatalogItem, error) {
	items, err := s.catalogItems(ctx)
	if err != nil {
		return nil, err
	}
	q = strings.ToLower(strings.TrimSpace(q))
	var out []router.CatalogItem
	for _, it := range items {
		if !store.ValidShort(it.Short) {
			continue // cannot be put into a filter profile command
		}
		if q == "" {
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

func (s *Service) catalogItems(ctx context.Context) ([]router.CatalogItem, error) {
	s.cat.mu.Lock()
	defer s.cat.mu.Unlock()
	now := s.now()
	s.cat.lastUsed = now
	if s.cat.items != nil && now.Sub(s.cat.loaded) < catalogTTL {
		return s.cat.items, nil
	}
	ctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()
	items, err := s.r.Catalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("каталог приложений: %w", err)
	}
	s.cat.items, s.cat.loaded = items, now
	return items, nil
}

// dropIdleCatalog frees the catalog when nobody used it recently (called from the poll cycle).
func (s *Service) dropIdleCatalog(now time.Time) {
	s.cat.mu.Lock()
	defer s.cat.mu.Unlock()
	if s.cat.items != nil && now.Sub(s.cat.lastUsed) > catalogIdle {
		s.cat.items = nil
	}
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
		today.Rules[r.ID] = store.RuleDay{Minutes: s.st.Ledger.Used(r.ID, start, end), Hosts: s.st.Ledger.UsedByHost(r.ID, start, end)}
	}
	if h == nil {
		h = []store.DayRecord{}
	}
	return History{Days: h, Today: today}, nil
}
