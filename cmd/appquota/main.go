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
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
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

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: appquota <run|dry-run|uninstall|version> [flags]")
		return 2
	}
	mode, rest := args[0], args[1:]
	switch mode {
	case "version":
		fmt.Fprintln(stdout, version)
		return 0
	case service.ModeDryRun, service.ModeRun, "uninstall":
		return serve(mode, rest, stderr)
	default:
		fmt.Fprintf(stderr, "appquota: unknown mode %q\n", mode)
		return 2
	}
}

func serve(mode string, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(mode, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "/opt/etc/appquota/config.json", "config file")
	stateDir := fs.String("state-dir", "/opt/var/appquota", "directory for state.json and history.json")
	rci := fs.String("rci", router.DefaultEndpoint, "RCI endpoint")
	logPath := fs.String("log", "", "log file (rotated at 1 MB); empty = stderr")
	if err := fs.Parse(args); err != nil {
		return 2
	}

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

	cfg, err := store.LoadConfig(*cfgPath)
	if err != nil {
		logger.Printf("конфигурация: %v", err)
		return 1
	}
	rt := router.NewRCI(*rci)
	useRouterZone(rt, logger)
	svcMode := mode
	if mode == "uninstall" {
		svcMode = service.ModeRun
	}
	svc, err := service.New(service.Options{
		Router: rt,
		Config: cfg,
		Paths: service.Paths{
			Config:  *cfgPath,
			State:   filepath.Join(*stateDir, "state.json"),
			History: filepath.Join(*stateDir, "history.json"),
		},
		Log:     logger,
		Version: version,
		Mode:    svcMode,
	})
	if err != nil {
		logger.Printf("запуск: %v", err)
		return 1
	}
	if mode == "uninstall" {
		// run with the daemon stopped (uninstall.sh does that), otherwise it may re-apply profiles
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := svc.Uninstall(ctx); err != nil {
			logger.Printf("удаление: %v", err)
			fmt.Fprintf(stderr, "appquota: uninstall failed: %v\n", err)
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
	srv := &http.Server{Handler: web.NewHandler(svc), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("http: %v", err)
			stop()
		}
	}()
	logger.Printf("appquota %s запущен: режим %s, опрос каждые %d с, http %s", version, mode, cfg.PollIntervalSec, cfg.Listen)

	runErr := svc.Run(ctx) // returns after ctx is done, having saved state
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutCtx)
	if runErr != nil {
		logger.Printf("сохранение состояния при остановке: %v", runErr)
		return 1
	}
	logger.Printf("остановлен")
	return 0
}

// useRouterZone makes log timestamps use the router's local time zone (the Entware process has no TZ).
// Called once before any goroutine starts; on failure logs stay in UTC.
func useRouterZone(r router.Router, logger *log.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
