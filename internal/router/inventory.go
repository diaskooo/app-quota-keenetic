package router

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Host is a device known to the router (show ip hotspot), online or not.
type Host struct {
	MAC     string `json:"mac"`
	Name    string `json:"name"`
	IP      string `json:"ip,omitempty"`
	Active  bool   `json:"active"`
	Segment string `json:"segment,omitempty"`
}

// CatalogItem is an NTCE application or application group the classifier knows.
type CatalogItem struct {
	Kind  TargetKind `json:"kind"`
	ID    int        `json:"id"`
	Short string     `json:"short"`
	Long  string     `json:"long"`
	Group string     `json:"group,omitempty"` // application: its group's long name
	// GroupID is the application's group (category) id in the catalog. A connection may still be accounted
	// to another group by the classifier, so a group's traffic is not exactly the sum of its applications.
	GroupID int `json:"group_id,omitempty"`
}

// Hosts implements Router.
func (c *RCI) Hosts(ctx context.Context) ([]Host, error) {
	ans, err := c.do(ctx, []any{show(nil, "ip", "hotspot")})
	if err != nil {
		return nil, err
	}
	return parseHosts(ans[0])
}

func parseHosts(raw json.RawMessage) ([]Host, error) {
	var h struct {
		Show struct {
			IP struct {
				Hotspot struct {
					Host []struct {
						MAC       string `json:"mac"`
						Name      string `json:"name"`
						Hostname  string `json:"hostname"`
						IP        string `json:"ip"`
						Active    bool   `json:"active"`
						Interface struct {
							Name string `json:"name"`
						} `json:"interface"`
					} `json:"host"`
				} `json:"hotspot"`
			} `json:"ip"`
		} `json:"show"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("parse show ip hotspot: %w", err)
	}
	out := make([]Host, 0, len(h.Show.IP.Hotspot.Host))
	for _, x := range h.Show.IP.Hotspot.Host {
		name := x.Name
		if name == "" {
			name = x.Hostname
		}
		ip := x.IP
		if ip == "0.0.0.0" {
			ip = ""
		}
		out = append(out, Host{MAC: strings.ToLower(x.MAC), Name: name, IP: ip, Active: x.Active, Segment: x.Interface.Name})
	}
	return out, nil
}

// Catalog implements Router. The router answers with ~1.3 MB of JSON, so it is decoded as a stream:
// only the compact items stay in memory.
func (c *RCI) Catalog(ctx context.Context) ([]CatalogItem, error) {
	body, err := c.stream(ctx, []any{show(nil, "ntce", "groups"), show(nil, "ntce", "applications")})
	if err != nil {
		return nil, err
	}
	defer body.Close()
	items, err := parseCatalog(body)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("rci: пустой каталог приложений (служба NTCE выключена?)")
	}
	return items, nil
}

// parseCatalog walks the token stream and decodes the elements of every "group" and "application" array.
// Applications share their group's name string (groups come first in the answer), so the ~3700 items stay
// small enough to keep in memory.
func parseCatalog(r io.Reader) ([]CatalogItem, error) {
	dec := json.NewDecoder(r)
	var items []CatalogItem
	groupNames := map[int]string{}
	prev := ""
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return items, nil
		}
		if err != nil {
			return nil, fmt.Errorf("parse ntce catalog: %w", err)
		}
		if d, ok := tok.(json.Delim); ok && d == '[' && (prev == "group" || prev == "application") {
			kind := KindApplication
			if prev == "group" {
				kind = KindGroup
			}
			for dec.More() {
				var e struct {
					ID        int    `json:"id-num"`
					Short     string `json:"short"`
					Long      string `json:"long"`
					GroupID   int    `json:"group-id"`
					GroupLong string `json:"group-long"`
				}
				if err := dec.Decode(&e); err != nil {
					return nil, fmt.Errorf("parse ntce %s: %w", prev, err)
				}
				it := CatalogItem{Kind: kind, ID: e.ID, Short: e.Short, Long: e.Long}
				if kind == KindGroup {
					groupNames[e.ID] = e.Long
				} else {
					it.GroupID, it.Group = e.GroupID, e.GroupLong
					if name, ok := groupNames[e.GroupID]; ok && name == e.GroupLong {
						it.Group = name // shared string instead of a per-application copy
					}
				}
				items = append(items, it)
			}
		}
		prev, _ = tok.(string)
	}
}
