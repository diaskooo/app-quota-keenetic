package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/update"
	"github.com/diaskooo/app-quota-keenetic/internal/web"
)

// exitCode ends the service with a code for the supervisor (exitRestart, exitRemoved).
type exitCode struct {
	mu   sync.Mutex
	code int
	stop func() // cancels the service context: state is saved, the HTTP servers finish the current requests
}

func (e *exitCode) set(code int) {
	e.mu.Lock()
	e.code = code
	e.mu.Unlock()
	e.stop()
}

func (e *exitCode) get() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.code
}

// maintenance updates and removes appquota from the page (web.Maintainer).
type maintenance struct {
	// busy is held during an update or a removal, and kept after one succeeded (the process is going away): two of
	// them at the same time would replace the binary under each other or remove it while it is being replaced
	busy   sync.Mutex
	svc    *service.Service
	exit   *exitCode
	up     *update.Updater
	layout update.Layout
	log    *log.Logger
}

func newMaintenance(svc *service.Service, exit *exitCode, logPath string, logger *log.Logger) *maintenance {
	bin, err := os.Executable()
	if err != nil {
		bin = ""
	}
	// the binary is /opt/sbin/appquota: its OPKG root is two levels up
	root := "/opt"
	if bin != "" {
		root = filepath.Dir(filepath.Dir(bin))
	}
	return &maintenance{svc: svc, exit: exit, log: logger,
		up:     &update.Updater{Current: version, Binary: bin},
		layout: update.Layout{Root: root, Log: logPath}}
}

func (m *maintenance) System() web.System {
	method := m.layout.Method()
	return web.System{Version: version, Arch: update.Arch(), Install: method,
		CanUpdate: update.Arch() != "" && m.up.Binary != "", CanRemove: method != update.MethodPackage}
}

func (m *maintenance) CheckUpdate(ctx context.Context) (update.Release, error) {
	return m.up.Latest(ctx)
}

// errBusy: another update or removal is running, or one has finished and the service is restarting.
var errBusy = errors.New("уже идёт обновление или удаление appquota — дождитесь его окончания и обновите страницу")

func (m *maintenance) Update(ctx context.Context, tag string) error {
	if !m.busy.TryLock() {
		return errBusy
	}
	if err := m.up.Install(ctx, tag); err != nil {
		m.busy.Unlock()
		m.log.Printf("обновление до %s: %v", tag, err)
		return err
	}
	m.log.Printf("установлена версия %s, перезапуск", tag)
	m.exit.set(exitRestart)
	return nil
}

func (m *maintenance) Remove(ctx context.Context) error {
	if !m.System().CanRemove {
		return errors.New("appquota установлен пакетом opkg: удалите его командой opkg remove appquota в SSH Entware")
	}
	if !m.busy.TryLock() {
		return errBusy
	}
	was := m.svc.Uninstalled()
	if err := m.svc.Uninstall(ctx); err != nil {
		m.busy.Unlock()
		return err
	}
	err := error(nil)
	if m.svc.Status().Publish.On {
		err = m.svc.SetPublish(ctx, false)
	}
	if err == nil {
		err = m.svc.RevokeRCIToken(ctx) // the last router call
	}
	if err != nil {
		m.busy.Unlock()
		return unfinishedRemoval(m.svc, was, err)
	}
	m.log.Printf("удаление из веб-интерфейса: профили сняты, файлы будут удалены после остановки")
	m.exit.set(exitRemoved)
	return nil
}

// unfinishedRemoval handles a removal that failed after Uninstall: the files stay, so the mark "switched off" goes
// back to what it was (a service switched off on the page before stays off) — otherwise the service started again
// ("S99appquota start", as prerm suggests) or still running would not enforce. A retry repeats every step.
func unfinishedRemoval(svc *service.Service, was bool, err error) error {
	if !was {
		if cerr := svc.CancelUninstall(); cerr != nil {
			return errors.Join(err, cerr)
		}
	}
	return err
}

// controller is the service with the maintenance actions, as the web handler wants it.
type controller struct {
	*service.Service
	*maintenance
}

// supervise runs the service and restarts it (see supervisor); started by the init entry as a daemon.
func supervise(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	fs.SetOutput(stderr)
	f := newServiceFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(2 << 20) // it only waits: keep it small next to the service
	}
	bin, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "appquota: %v\n", err)
		return 1
	}
	childArgs := []string{"serve", "-config", *f.cfgPath, "-state-dir", *f.stateDir, "-log", *f.logPath}
	if *f.rci != "" {
		childArgs = append(childArgs, "-rci", *f.rci, "-auth", *f.authURL)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	s := &supervisor{
		start: func() (child, error) { return startChild(bin, childArgs, *f.logPath) },
		now:   time.Now,
		after: time.After,
		log:   appendLog(*f.logPath),
	}
	return s.run(ctx)
}

// startChild starts the service process. What the Go runtime prints on a panic or a fatal error (out of memory)
// goes to stderr only: it is appended to the log, or the log would show just "exited rc=2". After a rotation it
// lands in the .1 file.
func startChild(bin string, args []string, logPath string) (child, error) {
	cmd := exec.Command(bin, args...)
	cmd.Stderr = os.Stderr
	if logPath != "" {
		if lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			defer lf.Close() // the child has its own descriptor once started
			cmd.Stderr = lf
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return execChild{cmd}, nil
}

type execChild struct{ cmd *exec.Cmd }

func (c execChild) wait() int {
	err := c.cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

func (c execChild) term() { terminate(c.cmd.Process) }

// appendLog writes supervisor lines to the service's log file; opened for each line, since the service rotates
// the file.
func appendLog(path string) func(format string, a ...any) {
	return func(format string, a ...any) {
		line := time.Now().Format("2006/01/02 15:04:05 ") + fmt.Sprintf(format, a...) + "\n"
		if path == "" {
			os.Stderr.WriteString(line)
			return
		}
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			f.WriteString(line)
			f.Close()
		}
	}
}

// setMode prints or sets the config's mode. -if-unset sets it only when the config has none: install.sh carries
// the MODE= of an older init script over this way.
func setMode(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mode", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "/opt/etc/appquota/config.json", "config file")
	ifUnset := fs.Bool("if-unset", false, "set only when the config has no mode")
	want := ""
	if len(args) > 0 && (args[0] == store.ModeRun || args[0] == store.ModeDryRun) {
		want, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: appquota mode [run|dry-run] [-if-unset] [-config file]")
		return 2
	}
	if _, err := store.EnsureConfig(*cfgPath); err != nil {
		fmt.Fprintf(stderr, "appquota: конфигурация: %v\n", err)
		return 1
	}
	cfg, err := store.LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "appquota: конфигурация: %v\n", err)
		return 1
	}
	if want == "" {
		fmt.Fprintln(stdout, or(cfg.Mode, store.ModeDryRun))
		return 0
	}
	if cfg.Mode == want || (*ifUnset && cfg.Mode != "") {
		fmt.Fprintln(stdout, or(cfg.Mode, want))
		return 0
	}
	cfg.Mode = want
	if err := store.SaveConfig(*cfgPath, cfg); err != nil {
		fmt.Fprintf(stderr, "appquota: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, want)
	return 0
}

// reenable clears the mark "switched off" that uninstall (also "Отключить" on the page) leaves in the state: a
// switched-off service never blocks again. install.sh and the package's postinst run it with the service
// stopped, so a reinstallation enforces again.
func reenable(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reenable", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "/opt/var/appquota", "directory for state.json")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: appquota reenable [-state-dir dir]")
		return 2
	}
	changed, err := clearUninstalled(*stateDir)
	if err != nil {
		fmt.Fprintf(stderr, "appquota: состояние: %v\n", err)
		return 1
	}
	if changed {
		fmt.Fprintln(stdout, reenabledMsg)
	}
	return 0
}

const reenabledMsg = "appquota: сервис был отключён в веб-интерфейсе — после переустановки он снова включён"

// clearUninstalled removes the mark "switched off" from the state in stateDir; changed tells it was there.
func clearUninstalled(stateDir string) (changed bool, err error) {
	path := filepath.Join(stateDir, "state.json")
	st, err := store.LoadState(path)
	if err != nil || !st.Uninstalled {
		return false, err
	}
	st.Uninstalled = false
	if err := store.SaveState(path, st); err != nil {
		return false, err
	}
	return true, nil
}

// reenableMarker is put by the /opt archive (installation from the router's web panel: no Entware, so no install
// script runs). Its presence at start means the archive was just unpacked — a reinstallation, which enforces again
// as install.sh makes it (reenable). The service deletes it.
const reenableMarker = "share/appquota/reenable"

// reenableAfterUnpack runs reenable when the /opt archive has just been unpacked under root.
func reenableAfterUnpack(root, stateDir string, logger *log.Logger) {
	marker := filepath.Join(root, filepath.FromSlash(reenableMarker))
	if _, err := os.Stat(marker); err != nil {
		return
	}
	changed, err := clearUninstalled(stateDir)
	if err != nil {
		logger.Printf("переустановка: %v", err)
		return // the marker stays: the next start tries again
	}
	if changed {
		logger.Print(reenabledMsg)
	}
	if err := os.Remove(marker); err != nil {
		logger.Printf("переустановка: %v", err)
	}
}

func or(v, def string) string {
	if v != "" {
		return v
	}
	return def
}
