// meridian is the shared entry point for the HTTP gateway and dataset worker.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/build"
	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/server"
	"github.com/jclement/meridian/internal/stats"
	"github.com/jclement/meridian/internal/tiles"
	"github.com/spf13/cobra"
)

var version, commit, buildDate = "dev", "unknown", "unknown"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := root().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func root() *cobra.Command {
	label := fmt.Sprintf("%s (%s, %s)", version, commit, buildDate)
	command := &cobra.Command{Use: "meridian", Short: "Self-hosted maps, routing and elevation", Version: label, SilenceErrors: true, SilenceUsage: true}
	command.AddCommand(
		&cobra.Command{Use: "serve", Short: "Run the HTTP gateway", Args: cobra.NoArgs, RunE: withDatabase(true, serve)},
		&cobra.Command{Use: "worker", Short: "Run the dataset builder", Args: cobra.NoArgs, RunE: withDatabase(false, worker)},
		adminCommand(),
		&cobra.Command{Use: "version", Short: "Show build information", Args: cobra.NoArgs, Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "meridian %s %s %s/%s\n", label, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		}},
	)
	return command
}

func withDatabase(needsPassword bool, run func(*cobra.Command, config.Config, *sql.DB) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if needsPassword {
			if err := auth.ValidateAdminPassword(cfg.AdminPassword); err != nil {
				return err
			}
		}
		slog.SetDefault(slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: cfg.LogLevel})))
		database, err := db.Open(cmd.Context(), cfg.DataDir)
		if err != nil {
			return err
		}
		defer database.Close()
		return run(cmd, cfg, database)
	}
}

func serve(cmd *cobra.Command, cfg config.Config, database *sql.DB) error {
	reader, err := db.OpenReader(cmd.Context(), cfg.DataDir)
	if err != nil {
		return fmt.Errorf("opening gateway read pool: %w", err)
	}
	defer reader.Close()
	store := auth.Store{DB: database, Reader: reader}
	admin, err := auth.NewAdmin(cmd.Context(), store, cfg.AdminPassword, cfg.SessionSecret, cfg.PublicURL.String(), cfg.TrustCloudflare)
	if err != nil {
		return err
	}
	access := &auth.Access{Store: store, TrustCloudflare: cfg.TrustCloudflare}
	ctx, cancel := context.WithCancel(cmd.Context())
	done := make(chan struct{})
	go func() { defer close(done); access.FlushLastUsed(ctx) }()
	defer func() { cancel(); <-done }()
	datasets := tiles.New(cfg.DataDir)
	defer datasets.Close()
	usage := stats.New(database, reader)
	usageCtx, stopUsage := context.WithCancel(context.Background())
	usageDone := make(chan struct{})
	go func() { defer close(usageDone); usage.Run(usageCtx) }()
	defer func() { stopUsage(); <-usageDone }()
	return server.Run(ctx, cfg.Listen, server.New(ctx, cfg, version, admin, access, datasets, usage, jobs.Store{DB: database}, reader))
}

func worker(cmd *cobra.Command, cfg config.Config, database *sql.DB) error {
	if err := cfg.ValidateWorkerMemory(); err != nil {
		return err
	}
	store := jobs.Store{DB: database}
	slog.Info("worker initialized")
	return (jobs.Worker{Store: store, DataDir: cfg.DataDir, Builder: build.New(cfg, store)}).Run(cmd.Context())
}
