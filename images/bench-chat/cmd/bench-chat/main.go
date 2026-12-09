// Command bench-chat serves Open WebUI an OpenAI-compatible API in which
// every chat is a Claude Code session (docs/plans/2026-12-08-chat-bench-agents-plan.md).
//
//	bench-chat [serve]        run the bridge (configuration: BENCH_CHAT_* env)
//	bench-chat stub-claude …  the fake claude CLI used in stub mode
//	bench-chat version
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/bridge"
	"github.com/gjcourt/homelab/images/bench-chat/internal/stub"
)

var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, "bench-chat:", err)
			os.Exit(1)
		}
	case "stub-claude":
		os.Exit(stub.Main(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "usage: bench-chat [serve|stub-claude|version]\n")
		os.Exit(2)
	}
}

func serve() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := bridge.FromEnv()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	srv, err := bridge.New(ctx, cfg, log)
	if err != nil {
		return err
	}
	api := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	met := &http.Server{Addr: cfg.MetricsListen, Handler: srv.MetricsHandler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	for _, h := range []*http.Server{api, met} {
		go func() {
			if err := h.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	srv.StartCleanup(ctx)

	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	// Turns run for minutes, so don't wait on them: closing the connections
	// cancels each turn, which stops its process group. The sessions resume
	// on the next message.
	sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stop() // ends the cleanup loop, which Close waits for
	_ = api.Shutdown(sctx)
	_ = api.Close()
	_ = met.Close()
	_ = srv.Close()
	log.LogAttrs(context.Background(), slog.LevelInfo, "stopped")
	return err
}
