// Command comfyloft-server is the local service behind Comfy Loft: it runs ComfyUI
// workflows and offers them to the canvas as models. It speaks its own protocol
// (`/api/...`), not OpenAI's.
//
// It is a single statically linked binary: no interpreter, no virtualenv, no
// node_modules. Configuration comes from the environment (see README), and all
// mutable state lives in the data directory.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"comfyloft/internal/config"
	"comfyloft/internal/logx"
	"comfyloft/internal/server"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "startup failed:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := logx.New("server")

	app, err := server.New(cfg, logger)
	if err != nil {
		return err
	}

	if !config.IsLoopbackHost(cfg.ServerHost) {
		logger.Warn("listening on %s with no authentication: anyone who can reach this address can run workflows, read their artifacts and drive a canvas's agent", cfg.ServerHost)
	}

	address := net.JoinHostPort(cfg.ServerHost, fmt.Sprint(cfg.ServerPort))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", address, err)
	}

	httpServer := &http.Server{
		Handler:           app.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		// No global write timeout: a video generation legitimately holds a request
		// open for minutes, and cancelling it must come from the client or ComfyUI.
		IdleTimeout: 120 * time.Second,
	}

	logger.Info("ComfyUI server %s listening on http://%s", config.Version, address)
	logger.Info("ComfyUI: %s | workflows: %s", cfg.ComfyURL, cfg.WorkflowDir)

	// The cleaner is stopped, then waited for. Two channels, because a loop that closes its own "done"
	// on the way out can never be told to stop: with a retention window configured, waiting on it used to
	// block shutdown until the next tick — an hour, by default.
	cleanupStop := make(chan struct{})
	cleanupDone := make(chan struct{})
	if cfg.TaskRetentionDays > 0 || cfg.MaxStoredTasks > 0 {
		go taskCleanupLoop(cfg, app, cleanupStop, cleanupDone)
	} else {
		close(cleanupDone)
	}

	serveErr := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serveErr:
		if err != nil {
			return err
		}
	case received := <-signals:
		logger.Info("received %s, shutting down", received)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("HTTP shutdown timed out: %s", err)
	}
	app.Close()
	app.Tasks().Close()
	close(cleanupStop)
	<-cleanupDone
	logger.Info("stopped")
	return nil
}

// taskCleanupLoop periodically prunes finished run records, under the limits `TASK_RETENTION_DAYS` and
// `MAX_STORED_TASKS` name. It never deletes a file: a run's artifacts belong to the canvas that holds it,
// and that canvas's own file collector is what decides whether anything still names one.
//
// stop is closed by the shutdown path and done is closed by this function: the two are different
// questions, and answering "it is not stopping" with the channel that means "it has stopped" is how the
// server used to wait for the next tick on its way out.
func taskCleanupLoop(cfg *config.Config, app *server.Server, stop, done chan struct{}) {
	defer close(done)
	interval := time.Duration(cfg.CleanupIntervalMs) * time.Millisecond
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			app.Tasks().Cleanup(cfg.TaskRetentionDays, cfg.MaxStoredTasks)
		case <-stop:
			return
		}
	}
}
