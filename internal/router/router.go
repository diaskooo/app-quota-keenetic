package router

import (
	"context"
	"time"
)

// TargetKind is the kind of traffic a quota rule targets.
type TargetKind string

const (
	KindApplication TargetKind = "application" // an NTCE application
	KindGroup       TargetKind = "group"       // an NTCE application group (category)
	// KindHost is all traffic of the host, from the router's own per-host accounting (show ip hotspot chart),
	// not from NTCE. Its ID is 0.
	KindHost TargetKind = "host"
)

// Target is an NTCE application or application group (category), or all traffic of the host (KindHost).
type Target struct {
	Kind TargetKind `json:"kind"`
	ID   int        `json:"id"`
}

// Query asks for the traffic history of one target on one host.
// Detail selects the rrd resolution: 0 = 3 s, 1 = 60 s, 2 = 180 s, 3 = 1440 s buckets, 64 points each.
type Query struct {
	MAC    string
	Target Target
	Detail int
}

// StepSeconds returns the bucket width of an rrd detail level. NTCE rrd (applications, groups) and the per-host
// chart have the same steps: 3, 60, 180 and 1440 s (KN-2310, KeeneticOS 5.2: the fixtures and a check on
// 2026-12-02; earlier notes had 1350 s for NTCE at detail 3). A point is stamped with the end of its bucket and
// is listed once the bucket is closed.
func StepSeconds(detail int) float64 {
	switch detail {
	case 0:
		return 3
	case 1:
		return 60
	case 2:
		return 180
	}
	return 1440
}

// Point is one rrd bucket: Uptime is the router uptime (seconds) the bucket is stamped with,
// Bytes the traffic within the bucket.
type Point struct {
	Uptime float64
	Bytes  int64
}

// Series is the answer to a Query. Missing means the router has no data for this target on this host
// (never seen / unknown id) — callers treat it as zero traffic. Err is set when this particular query failed.
type Series struct {
	Query   Query
	Points  []Point // newest first, as returned by the router
	Missing bool
	Err     error
}

// NTCEHealth describes whether the traffic classifier is alive and accounting.
type NTCEHealth struct {
	ServiceEnabled bool `json:"service_enabled"` // "service ntce" present in running-config
	StatsEnabled   bool `json:"stats_enabled"`   // statistics collector on: no "ntce stats disable" in running-config
	DatabaseHosts  int  `json:"database_hosts"`  // hosts in the statistics database
}

// State is the per-cycle snapshot of router facts the service needs.
type State struct {
	Uptime  float64        // seconds since boot
	Synced  bool           // NTP synchronized
	Zone    *time.Location // router local time zone; nil if the router did not report one
	NTCE    NTCEHealth
	Present map[string]map[Target]bool // MAC -> targets (applications and their groups) seen on the host
	Filter  FilterConfig               // NTCE filter profiles and assignments from running-config
	Shapes  map[string]Shape           // MAC -> host speed limit from running-config
	QoS     map[string]int             // IntelliQoS groupset -> configured priority (absent = default)
	Proxies map[string]Proxy           // web server reverse proxies ("ip http proxy") by name
	KeenDNS string                     // the router's KeenDNS name ("<name>.keenetic.name"), "" if none
}

// Router is the only abstraction in the project: the real RCI client and a fake for tests.
type Router interface {
	State(ctx context.Context) (State, error)
	Series(ctx context.Context, qs []Query) ([]Series, error)
	// Exec runs CLI commands in order; per-command errors are reported in the results.
	Exec(ctx context.Context, cmds []string) ([]ExecResult, error)
	// Hosts lists the devices the router knows (for choosing group members in the UI).
	Hosts(ctx context.Context) ([]Host, error)
	// Catalog lists NTCE applications and groups (large; callers cache it).
	Catalog(ctx context.Context) ([]CatalogItem, error)
	// Authenticate checks the login and password of a Keenetic user; ErrBadCredentials when they are wrong.
	Authenticate(ctx context.Context, login, password string) error
	// UserTags lists the access tags of a Keenetic user ("http" = web interface, "cli", ...); nil when there is
	// no such user in the configuration.
	UserTags(ctx context.Context, login string) ([]string, error)
	// SetProxy creates or changes the web server reverse proxy name, or removes it (p = nil), and saves the
	// configuration.
	SetProxy(ctx context.Context, name string, p *Proxy) error

	// Access is how RCI is reached: with an access token, without authentication (obsolete) or not at all.
	Access() Access
	// SetAccessToken keeps the owner's RCI access token after checking it with a request; "" issues a new
	// token automatically. appquota's previous token is deleted on the router.
	SetAccessToken(ctx context.Context, token string) error
	// RevokeAccessToken deletes the tokens appquota issued and stops issuing new ones (uninstall).
	RevokeAccessToken(ctx context.Context) error
}
