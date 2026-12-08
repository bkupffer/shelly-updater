// Command shelly-updater caches Shelly firmware and installs it on Shellys
// without internet access. It runs as a Home Assistant add-on.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/bkupffer/shelly-updater/internal/core"
	"github.com/bkupffer/shelly-updater/internal/firmware"
	"github.com/bkupffer/shelly-updater/internal/shelly"
	"github.com/bkupffer/shelly-updater/internal/web"
)

func main() {
	dataDir := flag.String("data", env("DATA_DIR", "/data"), "state and firmware cache directory")
	port := flag.Int("port", envInt("PORT", 8077), "HTTP port for the UI (Ingress) and the firmware files")
	uiAllowAll := flag.Bool("ui-allow-all", os.Getenv("UI_ALLOW_ALL") == "1", "serve the UI to any address, not only Ingress (development)")
	refresh := flag.Duration("refresh", 24*time.Hour, "how often to check for new firmware")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fw := firmware.NewManager(filepath.Join(*dataDir, "fw"), firmware.NewHTTPClient())
	c, err := core.New(core.Options{
		DataDir:         *dataDir,
		FilePort:        *port,
		RefreshInterval: *refresh,
	}, fw, shelly.NewClient(5*time.Second), log)
	if err != nil {
		log.Error("start", "err", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort("", strconv.Itoa(*port)),
		Handler:           (&web.Server{Core: c, Log: log, UIAllowAll: *uiAllowAll, BaseCtx: ctx}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		log.Error("listen", "err", err)
		os.Exit(1)
	}

	go c.Run(ctx)
	go c.Scan(ctx)

	log.Info("started", "port", *port, "data", *dataDir, "ui_allow_all", *uiAllowAll)
	if *uiAllowAll {
		fmt.Printf("\n  Open the UI: http://localhost:%d/\n\n", *port)
	}

	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}
