package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestNewer(t *testing.T) {
	tests := []struct {
		tag, cur string
		want     bool
	}{
		{"v0.2.0", "v0.1.1", true},
		{"v0.2.0", "v0.2.0", false},
		{"v0.2.0", "v0.2.0-3-gabcdef0", false}, // a build after the tag is not older than it
		{"v0.2.1", "v0.2.0-3-gabcdef0-dirty", true},
		{"v0.10.0", "v0.9.9", true},
		{"v0.1.0", "v0.2.0", false},
		{"v0.2.0", "dev", true},
		{"latest", "v0.1.0", false},
	}
	for _, tc := range tests {
		if got := Newer(tc.tag, tc.cur); got != tc.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", tc.tag, tc.cur, got, tc.want)
		}
	}
}

// release serves a fake GitHub: the latest-release API and the release files of tag.
type release struct {
	tag     string
	archive []byte
	sums    string
}

func (rel *release) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			http.Error(w, "no user agent", http.StatusForbidden)
			return
		}
		dl := "/" + Repo + "/releases/download/" + rel.tag + "/"
		switch r.URL.Path {
		case "/repos/" + Repo + "/releases/latest":
			fmt.Fprintf(w, `{"tag_name": %q, "html_url": "https://github.com/%s/releases/tag/%s"}`, rel.tag, Repo, rel.tag)
		case dl + SumsFile:
			fmt.Fprint(w, rel.sums)
		case dl + "appquota-mipsel.tar.gz":
			w.Write(rel.archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// archive builds a release archive like build.ps1 package does.
func archive(t *testing.T, bin []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range []struct {
		name string
		body []byte
	}{{"appquota/install.sh", []byte("#!/bin/sh\n")}, {"appquota/appquota", bin}, {"appquota/LICENSE", []byte("MIT")}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(f.body)
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func newRelease(t *testing.T, tag string, bin []byte) *release {
	a := archive(t, bin)
	sum := sha256.Sum256(a)
	return &release{tag: tag, archive: a,
		sums: hex.EncodeToString(sum[:]) + "  appquota-mipsel.tar.gz\n" + strings.Repeat("0", 64) + "  appquota-aarch64.tar.gz\n"}
}

func updater(t *testing.T, srv *httptest.Server, version string) (*Updater, string) {
	bin := filepath.Join(t.TempDir(), "appquota")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Updater{API: srv.URL, Download: srv.URL, Arch: "mipsel", Current: "v0.1.1", Binary: bin,
		Check: func(ctx context.Context, path string) (string, error) { return version, nil }}, bin
}

func TestLatestAndInstall(t *testing.T) {
	rel := newRelease(t, "v0.2.0", []byte("new binary"))
	u, bin := updater(t, rel.server(t), "v0.2.0")

	r, err := u.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if r.Latest != "v0.2.0" || !r.Newer || r.Current != "v0.1.1" || !strings.HasSuffix(r.URL, "/tag/v0.2.0") {
		t.Errorf("release = %+v", r)
	}
	if err := u.Install(context.Background(), r.Latest); err != nil {
		t.Fatalf("Install: %v", err)
	}
	got, _ := os.ReadFile(bin)
	if string(got) != "new binary" {
		t.Errorf("binary = %q, want the new one", got)
	}
	if st, _ := os.Stat(bin); st.Mode().Perm()&0o100 == 0 && os.PathSeparator == '/' {
		t.Errorf("binary mode %v, want executable", st.Mode())
	}
}

func TestInstallKeepsOldBinaryOnBadDownload(t *testing.T) {
	tests := []struct {
		name    string
		rel     func(*release)
		version string
		wantErr string
	}{
		{"checksum", func(r *release) { r.sums = strings.Repeat("ab", 32) + "  appquota-mipsel.tar.gz\n" }, "v0.2.0", "контрольная сумма"},
		{"not in sums", func(r *release) { r.sums = "" }, "v0.2.0", "нет appquota-mipsel.tar.gz"},
		{"no binary in archive", func(r *release) {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			tw := tar.NewWriter(zw)
			tw.Close()
			zw.Close()
			r.archive = buf.Bytes()
			sum := sha256.Sum256(r.archive)
			r.sums = hex.EncodeToString(sum[:]) + "  appquota-mipsel.tar.gz\n"
		}, "v0.2.0", "нет appquota/appquota"},
		{"wrong version", func(*release) {}, "v0.1.9", "сообщает"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rel := newRelease(t, "v0.2.0", []byte("new binary"))
			tc.rel(rel)
			u, bin := updater(t, rel.server(t), tc.version)
			err := u.Install(context.Background(), "v0.2.0")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Install error = %v, want %q", err, tc.wantErr)
			}
			if got, _ := os.ReadFile(bin); string(got) != "old" {
				t.Errorf("binary = %q, want the old one kept", got)
			}
			assertOnlyBinary(t, bin)
		})
	}
}

// assertOnlyBinary: no temporary files are left next to the binary.
func assertOnlyBinary(t *testing.T, bin string) {
	t.Helper()
	ents, err := os.ReadDir(filepath.Dir(bin))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != filepath.Base(bin) {
			t.Errorf("file left next to the binary: %s", e.Name())
		}
	}
}

// Two installs at the same time (two pages, a repeated click): neither spoils the other's download, both end
// with the new binary in place.
func TestOverlappingInstalls(t *testing.T) {
	rel := newRelease(t, "v0.2.0", []byte("new binary"))
	u, bin := updater(t, rel.server(t), "v0.2.0")
	firstChecked, secondDone := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	calls := 0
	u.Check = func(ctx context.Context, path string) (string, error) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first { // the first install waits, its file downloaded, until the second one has finished
			close(firstChecked)
			<-secondDone
		}
		return "v0.2.0", nil
	}
	errA := make(chan error, 1)
	go func() { errA <- u.Install(context.Background(), "v0.2.0") }()
	<-firstChecked
	errB := u.Install(context.Background(), "v0.2.0")
	close(secondDone)
	if err := <-errA; err != nil {
		t.Errorf("first install: %v", err)
	}
	if errB != nil {
		t.Errorf("second install: %v", errB)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new binary" {
		t.Errorf("binary = %q", got)
	}
	assertOnlyBinary(t, bin)
}

func TestInstallRejectsBadTag(t *testing.T) {
	u := &Updater{Binary: "x", Arch: "mipsel"}
	for _, tag := range []string{"../../evil", "v1.2.3-/../../other/repo", "v1.2.3/../x", "v1.2.3-rc.1?x=1", "v1.2.3-", "v+1.2.3"} {
		if err := u.Install(context.Background(), tag); err == nil || !strings.Contains(err.Error(), "непонятная версия") {
			t.Errorf("Install(%q) = %v, want the tag refused", tag, err)
		}
	}
}

func TestLayoutMethodAndRemove(t *testing.T) {
	root := t.TempDir()
	mk := func(p, body string) {
		full := filepath.Join(root, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"sbin/appquota", "sbin/appquota.new-123", "etc/appquota/config.json", "var/appquota/state.json", "share/appquota/LICENSE"} {
		mk(p, "x")
	}
	l := Layout{Root: root, Log: filepath.Join(root, "appquota.log")}
	mk("appquota.log", "log")
	if m := l.Method(); m != MethodOpt {
		t.Errorf("bare /opt: method %q, want opt", m)
	}
	mk("bin/opkg", "entware")
	if m := l.Method(); m != MethodEntware {
		t.Errorf("with Entware: method %q, want entware", m)
	}
	if err := l.Remove(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	for _, p := range []string{"sbin/appquota", "sbin/appquota.new-123", "etc/appquota", "var/appquota", "share/appquota", "appquota.log"} {
		if _, err := os.Stat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("%s left after Remove", p)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "bin", "opkg")); err != nil {
		t.Errorf("Entware file removed: %v", err)
	}

	mk("lib/opkg/info/appquota.control", "Package: appquota")
	mk("sbin/appquota", "x")
	if m := l.Method(); m != MethodPackage {
		t.Errorf("package: method %q, want ipk", m)
	}
	if err := l.Remove(); err == nil || !strings.Contains(err.Error(), "opkg remove") {
		t.Errorf("Remove of a package = %v, want refusal", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sbin", "appquota")); err != nil {
		t.Errorf("package files removed: %v", err)
	}
}
