// Package update replaces the appquota binary with a newer release from GitHub (from the web page, without SSH)
// and tells how appquota was installed, which decides how it is removed.
package update

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Repo is the GitHub repository of the releases.
const Repo = "diaskooo/app-quota-keenetic"

// SumsFile lists the SHA-256 of every release file ("<hex>  <name>", as sha256sum writes it).
const SumsFile = "SHA256SUMS"

// Arch is the release name of the running architecture: "mipsel" or "aarch64" ("" when there is no build).
func Arch() string {
	switch runtime.GOARCH {
	case "mipsle":
		return "mipsel"
	case "arm64":
		return "aarch64"
	}
	return ""
}

// Updater checks for and installs releases. Zero fields take the defaults.
type Updater struct {
	API      string       // GitHub API, default https://api.github.com
	Download string       // release downloads, default https://github.com
	Repo     string       // default Repo
	Arch     string       // default Arch()
	Current  string       // running version (git describe: v1.2.3, v1.2.3-4-gabcdef, dev)
	Binary   string       // the binary to replace
	Client   *http.Client // default: 30 s timeout per request
	// Check runs the downloaded binary before it replaces the old one and returns what "version" prints;
	// default: execute it.
	Check func(ctx context.Context, path string) (string, error)
}

// Release is the latest published release.
type Release struct {
	Current string `json:"current"`
	Latest  string `json:"latest"`
	Newer   bool   `json:"newer"` // Latest is newer than Current
	URL     string `json:"url"`   // release page
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (u *Updater) repo() string { return or(u.Repo, Repo) }
func (u *Updater) arch() string { return or(u.Arch, Arch()) }

func or(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

func (u *Updater) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "appquota/"+u.Current) // GitHub rejects requests without one
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return resp, nil
}

// Latest asks GitHub for the latest release (pre-releases are not offered).
func (u *Updater) Latest(ctx context.Context) (Release, error) {
	url := or(u.API, "https://api.github.com") + "/repos/" + u.repo() + "/releases/latest"
	resp, err := u.get(ctx, url)
	if err != nil {
		return Release{}, fmt.Errorf("последний выпуск: %w", err)
	}
	defer resp.Body.Close()
	var a struct {
		Tag string `json:"tag_name"`
		URL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&a); err != nil {
		return Release{}, fmt.Errorf("последний выпуск: ответ GitHub: %w", err)
	}
	if _, ok := parseVersion(a.Tag); !ok {
		return Release{}, fmt.Errorf("последний выпуск: непонятная версия %q", a.Tag)
	}
	return Release{Current: u.Current, Latest: a.Tag, Newer: Newer(a.Tag, u.Current), URL: a.URL}, nil
}

// Install downloads the release archive of tag for this architecture, checks it against the release's
// SHA256SUMS, checks that the new binary runs and reports tag, and puts it in place of Binary. The running process
// keeps the old binary until it is restarted.
func (u *Updater) Install(ctx context.Context, tag string) error {
	// the tag goes into the download URL: only a release tag, nothing that could lead elsewhere ("v1-/../..")
	if !tagRE.MatchString(tag) {
		return fmt.Errorf("непонятная версия %q", tag)
	}
	if u.arch() == "" || u.Binary == "" {
		return errors.New("обновление не поддерживается для этой сборки")
	}
	name := "appquota-" + u.arch() + ".tar.gz"
	base := or(u.Download, "https://github.com") + "/" + u.repo() + "/releases/download/" + tag + "/"
	want, err := u.sum(ctx, base+SumsFile, name)
	if err != nil {
		return err
	}
	resp, err := u.get(ctx, base+name)
	if err != nil {
		return fmt.Errorf("загрузка %s: %w", name, err)
	}
	defer resp.Body.Close()

	// a file of this call only, next to the binary (the rename stays on one file system): another install running
	// at the same time must not truncate, remove or rename it
	f, err := os.CreateTemp(filepath.Dir(u.Binary), filepath.Base(u.Binary)+".new-*")
	if err != nil {
		return fmt.Errorf("временный файл: %w", err)
	}
	tmp := f.Name()
	f.Close()
	defer os.Remove(tmp) // no-op once renamed
	h := sha256.New()
	if err := extractBinary(io.TeeReader(io.LimitReader(resp.Body, 64<<20), h), tmp); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s: контрольная сумма %s не совпадает с %s из %s — файл повреждён", name, got, want, SumsFile)
	}
	check := u.Check
	if check == nil {
		check = runVersion
	}
	v, err := check(ctx, tmp)
	if err != nil {
		return fmt.Errorf("новая версия не запускается: %w", err)
	}
	if v != tag {
		return fmt.Errorf("новая версия сообщает %q вместо %q", v, tag)
	}
	if err := os.Rename(tmp, u.Binary); err != nil {
		return fmt.Errorf("замена %s: %w", u.Binary, err)
	}
	return nil
}

// sum finds the SHA-256 of file in the release's SHA256SUMS.
func (u *Updater) sum(ctx context.Context, url, file string) (string, error) {
	resp, err := u.get(ctx, url)
	if err != nil {
		return "", fmt.Errorf("загрузка %s: %w", SumsFile, err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 64<<10))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == file && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("чтение %s: %w", SumsFile, err)
	}
	return "", fmt.Errorf("в %s нет %s", SumsFile, file)
}

// extractBinary writes the appquota/appquota entry of a release archive to path (mode 0755) and reads the
// archive to its end, so that a hash of the stream covers the whole file.
func extractBinary(r io.Reader, path string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("архив: %w", err)
	}
	tr := tar.NewReader(zr)
	found := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("архив: %w", err)
		}
		if found || hdr.Typeflag != tar.TypeReg || strings.TrimPrefix(hdr.Name, "./") != "appquota/appquota" {
			continue
		}
		if err := writeFile(path, tr); err != nil {
			return err
		}
		found = true
	}
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return fmt.Errorf("архив: %w", err)
	}
	if !found {
		return errors.New("в архиве нет appquota/appquota")
	}
	return nil
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("запись %s: %w", path, err)
	}
	if err := f.Chmod(0o755); err != nil { // the file may exist already (os.CreateTemp makes it 0600)
		f.Close()
		return fmt.Errorf("запись %s: %w", path, err)
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return fmt.Errorf("запись %s (место: df -h %s): %w", path, filepath.Dir(path), err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("запись %s: %w", path, err)
	}
	return f.Close()
}

func runVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Newer reports whether release tag is newer than the running version cur. A build after a tag
// (v1.2.3-4-gabcdef) counts as that tag; an unknown version (dev) is older than any release.
func Newer(tag, cur string) bool {
	t, ok := parseVersion(tag)
	if !ok {
		return false
	}
	c, ok := parseVersion(cur)
	if !ok {
		return true
	}
	for i := range t {
		if t[i] != c[i] {
			return t[i] > c[i]
		}
	}
	return false
}

// parseVersion reads vMAJOR.MINOR.PATCH, ignoring a git describe suffix ("-4-gabcdef", "-dirty").
// tagRE is a release tag: v1.2.3 or a pre-release v1.2.3-rc.1.
var tagRE = regexp.MustCompile(`^v\d{1,6}\.\d{1,6}\.\d{1,6}(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	v, ok := strings.CutPrefix(v, "v")
	if !ok {
		return out, false
	}
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
