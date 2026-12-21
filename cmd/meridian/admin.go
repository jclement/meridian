// Local operator commands use the same SQLite queue and catalog as the gateway.
package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/spf13/cobra"
)

func adminCommand() *cobra.Command {
	admin := &cobra.Command{Use: "admin", Short: "Manage the local meridian installation"}
	var name, groups, note, format string
	var jsonOutput bool
	create := &cobra.Command{Use: "create-key", Short: "Generate an API key and print the secret once", Args: cobra.NoArgs}
	create.Flags().StringVar(&name, "name", "", "Operator-visible name")
	create.Flags().StringVar(&groups, "groups", "tiles", "Comma-separated endpoint groups")
	create.Flags().StringVar(&note, "note", "", "Optional operator note")
	create.Flags().StringVar(&format, "format", "text", "Output format: text or json")
	create.Flags().BoolVar(&jsonOutput, "json", false, "Output key and metadata as JSON")
	_ = create.MarkFlagRequired("name")
	create.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		if format != "text" && format != "json" {
			return fmt.Errorf("choose text or json output")
		}
		key, token, err := (auth.Store{DB: database}).CreateKey(cmd.Context(), auth.KeyInput{Name: name, Groups: strings.Split(groups, ","), Note: note})
		if err != nil {
			return err
		}
		if jsonOutput || format == "json" {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				auth.Key
				Secret string `json:"secret"`
			}{key, token})
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), token)
		return err
	})
	admin.AddCommand(create, deleteKeyCommand(), queueBuildCommand(), listJobsCommand(), cancelJobCommand(), listDatasetsCommand(), retryPublishCommand())
	return admin
}

func deleteKeyCommand() *cobra.Command {
	command := &cobra.Command{Use: "delete-key <id>", Short: "Permanently delete an API key", Args: cobra.ExactArgs(1)}
	command.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		id, err := strconv.ParseInt(cmd.Flags().Args()[0], 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("provide a positive API key ID")
		}
		if err := (auth.Store{DB: database}).DeleteKey(cmd.Context(), id); err != nil {
			if auth.MissingKey(err) {
				return fmt.Errorf("API key %d does not exist", id)
			}
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), id)
		return err
	})
	return command
}

func queueBuildCommand() *cobra.Command {
	var action string
	command := &cobra.Command{Use: "build <dataset>", Short: "Queue a dataset build or rollback", Args: cobra.ExactArgs(1)}
	command.Flags().StringVar(&action, "action", "build", "Queue a build or rollback")
	command.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		job, err := (jobs.Store{DB: database}).Queue(cmd.Context(), cmd.Flags().Args()[0], action)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("the dataset or action is unavailable")
		}
		return printJobID(cmd, job, err)
	})
	return command
}

func retryPublishCommand() *cobra.Command {
	command := &cobra.Command{Use: "retry-publish <job-id>", Short: "Queue publication of kept, validated output", Args: cobra.ExactArgs(1)}
	command.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		id, err := strconv.ParseInt(cmd.Flags().Args()[0], 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("provide a positive job ID")
		}
		job, err := (jobs.Store{DB: database}).RetryPublish(cmd.Context(), id, "")
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("job %d does not exist", id)
		}
		return printJobID(cmd, job, err)
	})
	return command
}

func cancelJobCommand() *cobra.Command {
	command := &cobra.Command{Use: "cancel <job-id>", Short: "Cancel a queued job or request cancellation of a running job", Args: cobra.ExactArgs(1)}
	command.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		id, err := strconv.ParseInt(cmd.Flags().Args()[0], 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("provide a positive job ID")
		}
		job, err := (jobs.Store{DB: database}).Cancel(cmd.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("job %d is unavailable for cancellation", id)
		}
		return printJobID(cmd, job, err)
	})
	return command
}

func printJobID(cmd *cobra.Command, job jobs.Job, err error) error {
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), job.ID)
	return err
}

func listJobsCommand() *cobra.Command {
	var limit int
	var asJSON bool
	command := &cobra.Command{Use: "jobs", Short: "List recent dataset jobs", Args: cobra.NoArgs}
	command.Flags().IntVar(&limit, "limit", 100, "Maximum number of jobs")
	command.Flags().BoolVar(&asJSON, "json", false, "Output JSON")
	command.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		if limit <= 0 {
			return fmt.Errorf("--limit must be positive")
		}
		items, err := (jobs.Store{DB: database}).History(cmd.Context(), limit)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(items)
		}
		out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(out, "ID\tDATASET\tACTION\tSTATE\tSTEP\tPROGRESS\tLABEL\tETA (UTC)\tMESSAGE")
		for _, job := range items {
			total := "?"
			if job.ProgressTotal != nil {
				total = strconv.FormatInt(*job.ProgressTotal, 10)
			}
			progress := strings.TrimSpace(fmt.Sprintf("%d/%s %s", job.ProgressDone, total, job.ProgressUnit))
			eta := "-"
			if job.ETA != nil {
				eta = commandTime(*job.ETA)
			}
			message := job.Message
			// Keep error text on one line so a tool error cannot break the table.
			message = strings.Join(strings.Fields(message), " ")
			_, _ = fmt.Fprintf(out, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				job.ID, job.Dataset, job.Action, job.State, job.Step, progress, job.ProgressLabel, eta, message)
		}
		return out.Flush()
	})
	return command
}

func listDatasetsCommand() *cobra.Command {
	var asJSON bool
	command := &cobra.Command{Use: "datasets", Short: "List live and previous dataset generations", Args: cobra.NoArgs}
	command.Flags().BoolVar(&asJSON, "json", false, "Output JSON")
	command.RunE = withDatabase(false, func(cmd *cobra.Command, _ config.Config, database *sql.DB) error {
		items, err := (jobs.Store{DB: database}).ListDatasets(cmd.Context())
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(items)
		}
		out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(out, "DATASET\tROLE\tGENERATION\tBUILT (UTC)\tSOURCE (UTC)")
		for _, dataset := range items {
			writeGeneration(out, dataset.Name, "current", dataset.Current)
			writeGeneration(out, dataset.Name, "previous", dataset.Previous)
		}
		return out.Flush()
	})
	return command
}

func writeGeneration(out *tabwriter.Writer, dataset, role string, generation *jobs.Generation) {
	if generation == nil {
		_, _ = fmt.Fprintf(out, "%s\t%s\t-\t-\t-\n", dataset, role)
		return
	}
	_, _ = fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", dataset, role, generation.ID, commandTime(generation.Built), commandTime(generation.Source))
}

func commandTime(timestamp int64) string {
	if timestamp <= 0 {
		return "-"
	}
	return time.Unix(timestamp, 0).UTC().Format(time.RFC3339)
}
