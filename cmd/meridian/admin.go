// The admin command provisions initial API credentials without running the gateway.
package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/config"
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
	admin.AddCommand(create)
	return admin
}
