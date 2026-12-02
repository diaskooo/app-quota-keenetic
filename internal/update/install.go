package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Installation methods.
const (
	MethodPackage = "ipk"     // opkg package: opkg owns the files, removal is "opkg remove appquota"
	MethodEntware = "entware" // release archive and install.sh on top of Entware
	MethodOpt     = "opt"     // /opt archive unpacked by the router itself ("opkg disk"), no Entware
)

// Layout is where appquota lives under the OPKG root (/opt on the router).
type Layout struct {
	Root string // "/opt"
	Log  string // log file, its rotated copy is Log + ".1"
}

// Method tells how appquota was installed: by opkg, with install.sh on Entware, or as a bare /opt archive.
func (l Layout) Method() string {
	if exists(filepath.Join(l.Root, "lib", "opkg", "info", "appquota.control")) {
		return MethodPackage
	}
	if exists(filepath.Join(l.Root, "bin", "opkg")) || exists(filepath.Join(l.Root, "bin", "busybox")) {
		return MethodEntware
	}
	return MethodOpt
}

// files are appquota's own paths under Root: everything install.sh and the /opt archive put there or the
// service creates. Entware and other packages are never touched.
func (l Layout) files() []string {
	var out []string
	for _, p := range []string{
		"etc/init.d/S99appquota", "sbin/appquota", "sbin/appquota.new", "etc/appquota", "var/appquota",
		"var/run/appquota.pid", "share/appquota",
	} {
		out = append(out, filepath.Join(l.Root, filepath.FromSlash(p)))
	}
	// downloads of updates interrupted by a stop (Updater.Install: appquota.new-<random>)
	if tmp, err := filepath.Glob(filepath.Join(l.Root, "sbin", "appquota.new-*")); err == nil {
		out = append(out, tmp...)
	}
	if l.Log != "" {
		out = append(out, l.Log, l.Log+".1")
	}
	return out
}

// Remove deletes appquota's files (binary, init entry, config, state, examples, log). A package installation
// is refused: opkg keeps its own list of the files, "opkg remove appquota" must do it.
func (l Layout) Remove() error {
	if l.Method() == MethodPackage {
		return errors.New("appquota установлен пакетом opkg: удалите его командой opkg remove appquota")
	}
	var errs []error
	for _, p := range l.files() {
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("удаление файлов: %w", err)
	}
	return nil
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
