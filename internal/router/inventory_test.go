package router

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestParseHostsFixture(t *testing.T) {
	hosts, err := parseHosts(loadAnswers(t, "rci_show_ip_hotspot.json")[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 42 {
		t.Fatalf("hosts = %d, want 42", len(hosts))
	}
	active := 0
	var tablet Host
	for _, h := range hosts {
		if h.Active {
			active++
		}
		if h.MAC == "02:00:00:00:0a:01" {
			tablet = h
		}
		if h.MAC != strings.ToLower(h.MAC) {
			t.Errorf("MAC not lower case: %s", h.MAC)
		}
	}
	if active != 8 {
		t.Errorf("active = %d, want 8", active)
	}
	if tablet.Name != "TAB-01" || tablet.IP == "" || !tablet.Active || tablet.Segment != "Home" {
		t.Errorf("tablet = %+v", tablet)
	}
}

func TestCatalogStreamsRealAnswer(t *testing.T) {
	apps := loadAnswers(t, "rci_show_ntce_applications.json")[0]
	groups := loadAnswers(t, "rci_show_ntce_groups.json")[0]
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		switch p, _ := path(cmd); p {
		case "show.ntce.applications":
			return apps
		case "show.ntce.groups":
			return groups
		}
		t.Errorf("unexpected command %v", cmd)
		return json.RawMessage(`{}`)
	})
	items, err := NewRCI(srv.URL).Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var nApps, nGroups int
	var youtube, streaming CatalogItem
	for _, it := range items {
		switch it.Kind {
		case KindApplication:
			nApps++
			if it.ID == 28 {
				youtube = it
			}
		case KindGroup:
			nGroups++
			if it.ID == 2056 {
				streaming = it
			}
		}
	}
	if nApps != 3699 || nGroups != 52 {
		t.Errorf("apps=%d groups=%d, want 3699/52", nApps, nGroups)
	}
	if youtube != (CatalogItem{Kind: KindApplication, ID: 28, Short: "youtube", Long: "YouTube", Group: "Streaming", GroupID: 2056}) {
		t.Errorf("youtube = %+v", youtube)
	}
	if streaming != (CatalogItem{Kind: KindGroup, ID: 2056, Short: "streaming", Long: "Streaming"}) {
		t.Errorf("streaming = %+v", streaming)
	}
}

func TestCatalogEmptyIsError(t *testing.T) {
	srv := fixtureServer(t, func(cmd map[string]any) json.RawMessage {
		return json.RawMessage(`{"show":{"ntce":{"status":[{"status":"error","ident":"Ntce","message":"disabled"}]}}}`)
	})
	if _, err := NewRCI(srv.URL).Catalog(context.Background()); err == nil {
		t.Fatal("want error for an empty catalog")
	}
}
