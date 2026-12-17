// Command appquota enforces daily time quotas for applications on a Keenetic router.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"syscall"
	"time"
	// The zone database inside the binary (~450 KB): Entware rarely has zoneinfo installed, and without it
	// a zone with daylight saving time would be taken as a fixed offset — days and windows off by an hour.
	_ "time/tzdata"

	"github.com/diaskooo/app-quota-keenetic/internal/router"
	"github.com/diaskooo/app-quota-keenetic/internal/service"
	"github.com/diaskooo/app-quota-keenetic/internal/store"
	"github.com/diaskooo/app-quota-keenetic/internal/web"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

// tokenFile is the RCI access token next to the config (mode 0600; see router.Tokens).
const tokenFile = "rci-token"

func main() {
	// started as /opt/etc/init.d/S99appquota (a symlink to the binary): act as the init script
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == initName {
		os.Exit(runInit(os.Args[1:], os.Stdout))
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: appquota <command> [flags]
  serve       run the service; the mode (dry-run | run) is in the config, a missing config is created
  run         run the service blocking (older init scripts; the config's "mode" wins when set)
  dry-run     run the service observing only (older init scripts; the config's "mode" wins when set)
  mode        print the mode, or set it: appquota mode run|dry-run [-if-unset] [-config file]
  uninstall   remove appquota's profiles, speed limits and priorities from the router
  reenable    clear the "switched off" mark left by uninstall or the page: appquota reenable [-state-dir dir]
  init        act as the init script: appquota init start|stop|restart|status
  version     print the version`

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	mode, rest := args[0], args[1:]
	switch mode {
	case "version":
		fmt.Fprintln(stdout, version)
		return 0
	case "serve", service.ModeDryRun, service.ModeRun, "uninstall":
		return serve(mode, rest, stderr)
	case "supervise":
		return supervise(rest, stderr)
	case "mode":
		return setMode(rest, stdout, stderr)
	case "reenable":
		return reenable(rest, stdout, stderr)
	case "init":
		return runInit(rest, stdout)
	default:
		fmt.Fprintf(stderr, "appquota: unknown mode %q\n%s\n", mode, usage)
		return 2
	}
}

// serviceFlags are the flags of the service commands (serve, run, dry-run, uninstall, supervise).
type serviceFlags struct {
	cfgPath, stateDir, rci, authURL, logPath *string
}

func newServiceFlags(fs *flag.FlagSet) serviceFlags {
	return serviceFlags{
		cfgPath:  fs.String("config", "/opt/etc/appquota/config.json", "config file"),
		stateDir: fs.String("state-dir", "/opt/var/appquota", "directory for state.json and history.json"),
		rci:      fs.String("rci", router.DefaultEndpoint, "RCI endpoint"),
		authURL:  fs.String("auth", router.DefaultAuthEndpoint, "login endpoint of the router web interface (checks passwords)"),
		logPath:  fs.String("log", "", "log file (rotated at 1 MB); empty = stderr"),
	}
}

func serve(mode string, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(mode, flag.ContinueOnError)
	fs.SetOutput(stderr)
	f := newServiceFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, stateDir, rci, authURL, logPath := f.cfgPath, f.stateDir, f.rci, f.authURL, f.logPath

	var out io.Writer = stderr
	if *logPath != "" {
		rw, err := newRotatingWriter(*logPath, 1<<20)
		if err != nil {
			fmt.Fprintf(stderr, "appquota: open log: %v\n", err)
			return 1
		}
		defer rw.Close()
		out = rw
	}
	logger := log.New(out, "", log.LstdFlags)
	setMemoryDefaults()

	if mode == "serve" {
		// a new installation from an archive carries no config (an update must not overwrite one)
		if created, err := store.EnsureConfig(*cfgPath); err != nil {
			logger.Printf("конфигурация: %v", err)
			return 1
		} else if created {
			logger.Printf("создана пустая конфигурация %s (режим наблюдения)", *cfgPath)
		}
		if bin, err := os.Executable(); err == nil {
			reenableAfterUnpack(filepath.Dir(filepath.Dir(bin)), *stateDir, logger) // /opt/sbin/appquota -> /opt
		}
	}
	cfg, err := store.LoadConfig(*cfgPath)
	if err != nil {
		logger.Printf("конфигурация: %v", err)
		return 1
	}
	rt := router.NewRCI(*rci)
	rt.AuthEndpoint = *authURL
	if *authURL == router.DefaultAuthEndpoint { // an endpoint set by the owner is the only one used
		rt.AuthFallback = func() string { return homeAuthEndpoint(localAddrs) }
	}
	rt.Tokens = &router.Tokens{
		Path: filepath.Join(filepath.Dir(*cfgPath), tokenFile),
		CLI:  router.NdmcCLI(router.DefaultNdmc),
		Now:  time.Now,
		Log:  logger.Printf,
	}
	prepCtx, prepCancel := context.WithTimeout(context.Background(), 30*time.Second)
	rt.PrepareAccess(prepCtx) // issue the RCI access token, if needed, before the first request
	prepCancel()
	useRouterZone(rt, logger)
	var lan *web.LANServer // created below, after the handler that needs the service
	svcMode := mode
	switch mode {
	case "uninstall":
		svcMode = service.ModeRun
	case "serve":
		svcMode = service.ModeDryRun // while the config has no "mode"
	}
	svc, err := service.New(service.Options{
		Router: rt,
		Config: cfg,
		Paths: service.Paths{
			Config:  *cfgPath,
			State:   filepath.Join(*stateDir, "state.json"),
			History: filepath.Join(*stateDir, "history.json"),
		},
		Log:      logger,
		Version:  version,
		Mode:     svcMode,
		BindLAN:  func(addr string) error { return lan.Bind(addr) },
		LANAddrs: localAddrs,
	})
	if err != nil {
		logger.Printf("запуск: %v", err)
		return 1
	}
	if mode == "uninstall" {
		// run with the daemon stopped (uninstall.sh does that), otherwise it may re-apply profiles
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		was := svc.Uninstalled()
		if err := svc.Uninstall(ctx); err != nil {
			logger.Printf("удаление: %v", err)
			fmt.Fprintf(stderr, "appquota: uninstall failed: %v\n", err)
			return 1
		}
		// the last router call: the token is what the calls above went with
		if err := svc.RevokeRCIToken(ctx); err != nil {
			fmt.Fprintf(stderr, "appquota: uninstall failed: %v\n", unfinishedRemoval(svc, was, err))
			return 1
		}
		fmt.Fprintln(stderr, "appquota: профили aq_* удалены, собственные профили устройств не менялись")
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		logger.Printf("порт %s: %v", cfg.Listen, err)
		return 1
	}
	exit := &exitCode{stop: stop}
	m := newMaintenance(svc, exit, *logPath, logger)
	handler := web.NewHandler(controller{svc, m}, time.Now)
	// loopback is reached only through the KeenDNS proxy, which the browser talks to over HTTPS
	srv := web.NewServer(web.SecureCookies(handler))
	go func() {
		if err := srv.Serve(web.LimitListener(ln, web.MaxConns)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("http: %v", err)
			stop()
		}
	}()
	// the home-network address (lan_listen) is optional and can be changed from the page while running
	lan = web.NewLANServer(handler, logger.Printf)
	svc.StartLAN()
	logger.Printf("appquota %s запущен: режим %s, опрос каждые %d с, http %s", version, svc.Status().Mode, cfg.PollIntervalSec, cfg.Listen)

	runErr := svc.Run(ctx) // returns after ctx is done, having saved state
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutCtx)
	lan.Shutdown(shutCtx)
	if code := exit.get(); code == exitRemoved {
		// the state was saved on the way out: only now can the files go
		if err := m.layout.Remove(); err != nil {
			logger.Printf("удаление файлов: %v", err)
		}
		return exitRemoved
	} else if code == exitRestart {
		logger.Printf("перезапуск с новой версией")
		return exitRestart
	}
	if runErr != nil {
		logger.Printf("сохранение состояния при остановке: %v", runErr)
		return 1
	}
	logger.Printf("остановлен")
	return 0
}

// homeAuthEndpoint is the login endpoint of the router's web interface on its home-network address (bridge br0),
// "" when there is no such address.
func homeAuthEndpoint(addrs func() ([]service.LANAddr, error)) string {
	list, err := addrs()
	if err != nil {
		return ""
	}
	for _, a := range list {
		if a.Interface == "br0" {
			return "http://" + a.IP + "/auth"
		}
	}
	return ""
}

// localAddrs lists the router's private IPv4 addresses (home and guest segments are bridges: br0, br1, ...),
// bridges first: these are the choices for the home-network address of the page.
func localAddrs() ([]service.LANAddr, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("сетевые интерфейсы: %w", err)
	}
	var out []service.LANAddr
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if ip = ip.Unmap(); ok && ip.Is4() && ip.IsPrivate() {
				out = append(out, service.LANAddr{IP: ip.String(), Interface: ifc.Name})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		bi, bj := strings.HasPrefix(out[i].Interface, "br"), strings.HasPrefix(out[j].Interface, "br")
		if bi != bj {
			return bi
		}
		return out[i].Interface < out[j].Interface
	})
	return out, nil
}

// useRouterZone makes log timestamps use the router's local time zone (the Entware process has no TZ).
// Called once before any goroutine starts; on failure logs stay in UTC.
func useRouterZone(r router.Router, logger *log.Logger) {
	// as long as a poll cycle: a router short of memory builds State (running-config) for 5–10 s and more
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := r.State(ctx)
	if err != nil || st.Zone == nil {
		logger.Printf("часовой пояс роутера не получен (%v), журнал в UTC", err)
		return
	}
	time.Local = st.Zone
}

// setMemoryDefaults keeps the process small on a 128 MB router unless overridden by GOMEMLIMIT/GOGC.
func setMemoryDefaults() {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(8 << 20)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
}
