// Command reveille is a small web app for a home network: it finds devices
// with ARP, mDNS (Bonjour), SSDP (UPnP) and reverse DNS, lets you nickname
// them, and wakes them with Wake-on-LAN, by hand or on a schedule.
//
// All configuration comes from environment variables; see the README.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	_ "time/tzdata" // built-in time zone data, so schedules work in minimal images

	"github.com/davidpshaw/TravelersReveille/internal/config"
	"github.com/davidpshaw/TravelersReveille/internal/discovery"
	"github.com/davidpshaw/TravelersReveille/internal/events"
	"github.com/davidpshaw/TravelersReveille/internal/icmp"
	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
	"github.com/davidpshaw/TravelersReveille/internal/schedule"
	"github.com/davidpshaw/TravelersReveille/internal/store"
	"github.com/davidpshaw/TravelersReveille/internal/web"
	"github.com/davidpshaw/TravelersReveille/internal/wol"
)

// version is set at build time with -ldflags "-X main.version=1.0.0".
var version = "dev"

// main runs the app and exits with status 1 if it fails to start. Run as
// "reveille healthcheck" it instead checks a running instance (for Docker's
// HEALTHCHECK, since the image has no curl or wget).
//
// Parameters: none.
//
// Returns: nothing.
func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if err := run(); err != nil {
		slog.Error("reveille stopped", "err", err)
		os.Exit(1)
	}
}

// run starts every part of the app and blocks until SIGINT or SIGTERM.
//
// The order matters: the ICMP socket is opened while the process may still
// be root, then the data folder is handed to PUID/PGID and the process drops
// to that user, and only then is the database opened, so every file it
// creates belongs to the right user.
//
// Parameters: none.
//
// Returns:
//   - error: non-nil if start-up fails; nil after a clean shutdown.
func run() error {
	// New files (the database, its WAL, backups) are readable by their owner only.
	syscall.Umask(0o077)

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := newLogger(cfg.LogLevel)
	slog.SetDefault(log)
	log.Info("starting reveille", "version", version)
	// Say where each secret came from (never the secret itself), so a
	// misplaced setting is easy to spot in the log.
	if cfg.UIPasswordSource != "" {
		log.Info("UI password is on", "from", cfg.UIPasswordSource)
	}
	if cfg.DBKeySource != "" {
		log.Info("database key found", "from", cfg.DBKeySource)
	}

	ifaces, err := netinfo.List(cfg.Interfaces)
	if err != nil {
		return err
	}
	for _, i := range ifaces {
		log.Info("using interface", "name", i.Name, "ip", i.IP, "subnet", i.CIDR())
	}

	pinger, err := icmp.Open()
	if err != nil {
		log.Warn("ICMP ping unavailable; wake checks will use TCP probes only (add cap_add: NET_RAW)", "err", err)
	}

	if err := dropPrivileges(cfg.DataDir, cfg.PUID, cfg.PGID, log); err != nil {
		return err
	}

	oui, err := discovery.LoadOUI(cfg.OUIFile)
	if err != nil {
		log.Warn("vendor list could not be read", "file", cfg.OUIFile, "err", err)
	}

	st, err := store.Open(store.Options{DataDir: cfg.DataDir, Key: cfg.DBKey, Decrypt: cfg.DBDecrypt, Logger: log})
	if err != nil {
		return err
	}
	defer st.Close()
	if cfg.DBDecrypt {
		log.Warn("database decrypted; remove DB_DECRYPT and the key from your settings now")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	hub := events.NewHub()
	scanner := discovery.NewScanner(st, ifaces, oui, hub, log)
	waker := wol.NewWaker(ctx, st, ifaces, pinger, hub, log)
	sched := schedule.NewScheduler(st, waker, hub, log)

	srv, err := web.New(ctx, web.Deps{
		Store: st, Scanner: scanner, Waker: waker, Scheduler: sched, Hub: hub, Pinger: pinger,
		Ifaces: ifaces, OUICount: len(oui), Version: version, Password: cfg.UIPassword, Log: log,
	})
	if err != nil {
		return err
	}
	httpSrv := web.NewHTTPServer(cfg.HTTPAddr, srv)

	go scanner.Run(ctx)
	go sched.Run(ctx)

	errc := make(chan error, 1)
	go func() {
		log.Info("web UI listening", "addr", cfg.HTTPAddr, "login", cfg.UIPassword != "", "encrypted", st.Encrypted())
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errc:
		return fmt.Errorf("web server: %w", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

// newLogger creates a text logger at the requested level.
//
// Parameters:
//   - level: "debug", "info", "warn" or "error"; anything else means "info".
//
// Returns:
//   - *slog.Logger: the logger, writing to standard error.
func newLogger(level string) *slog.Logger {
	var l slog.Level
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: l}))
}

// dropPrivileges hands the data folder to PUID/PGID and switches the process
// to that user, when the app was started as root and PUID is set.
//
// Running as a normal user limits the damage if the app is ever
// compromised. Sockets opened before this call (the ICMP one) keep working.
//
// Parameters:
//   - dataDir: the data folder to give to the user.
//   - uid: the user ID to switch to, or -1 to stay as is.
//   - gid: the group ID to switch to (defaults to uid when -1).
//   - log: where to report what happened.
//
// Returns:
//   - error: non-nil if the folder can't be handed over or the switch fails.
func dropPrivileges(dataDir string, uid, gid int, log *slog.Logger) error {
	if uid < 0 || os.Geteuid() != 0 {
		if os.Geteuid() == 0 {
			log.Warn("running as root; set PUID and PGID to run as a normal user")
		}
		return nil
	}
	if gid < 0 {
		gid = uid
	}
	if _, err := os.Stat(dataDir); err == nil {
		err := filepath.WalkDir(dataDir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(path, uid, gid)
		})
		if err != nil {
			return fmt.Errorf("giving %s to %d:%d: %w", dataDir, uid, gid, err)
		}
	}
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	log.Info("running as a normal user", "uid", uid, "gid", gid)
	return nil
}

// healthcheck asks the running app's /api/health endpoint whether it is
// working.
//
// Parameters: none.
//
// Returns:
//   - int: the exit status, 0 if healthy and 1 if not.
func healthcheck() int {
	host := os.Getenv("HTTP_ADDR")
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	port := os.Getenv("HTTP_PORT")
	if port == "" {
		port = "8085"
	}
	client := &http.Client{Timeout: 4 * time.Second}
	res, err := client.Get("http://" + net.JoinHostPort(host, port) + "/api/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "health check returned", res.Status)
		return 1
	}
	return 0
}
