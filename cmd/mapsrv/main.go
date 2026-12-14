// mapsrv is the shared entry point for the HTTP gateway and dataset worker.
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

	"github.com/jclement/mapsrv/internal/config"
	"github.com/jclement/mapsrv/internal/db"
	"github.com/jclement/mapsrv/internal/server"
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
	command := &cobra.Command{Use: "mapsrv", Short: "Self-hosted maps, routing and elevation", Version: label, SilenceErrors: true, SilenceUsage: true}
	command.AddCommand(
		&cobra.Command{Use: "serve", Short: "Run the HTTP gateway", Args: cobra.NoArgs, RunE: withDatabase(true, serve)},
		&cobra.Command{Use: "worker", Short: "Run the dataset builder", Args: cobra.NoArgs, RunE: withDatabase(false, worker)},
		&cobra.Command{Use: "admin", Short: "Manage the local mapsrv installation"},
		&cobra.Command{Use: "version", Short: "Show build information", Args: cobra.NoArgs, Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "mapsrv %s %s %s/%s\n", label, runtime.Version(), runtime.GOOS, runtime.GOARCH)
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
		if needsPassword && cfg.AdminPassword == "" {
			return fmt.Errorf("set MAPSRV_ADMIN_PASSWORD before starting mapsrv serve")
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
	return server.Run(cmd.Context(), cfg.Listen, server.New(cfg, version))
}

func worker(cmd *cobra.Command, cfg config.Config, database *sql.DB) error {
	slog.Info("worker initialized")
	<-cmd.Context().Done()
	return nil
}
