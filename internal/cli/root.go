// SPDX-License-Identifier: GPL-3.0-or-later

// Package cli translates command-line input into application operations.
package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/samjetski/lilac/internal/secrets"

	"github.com/spf13/cobra"
)

type options struct {
	directory string
	json      bool
	version   string
}

func NewCommand(version string, stdout, stderr io.Writer) *cobra.Command {
	opts := options{version: version}
	root := &cobra.Command{
		Use:           "lilac",
		Short:         "Manage a local LLM gateway and agent configuration",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&opts.directory, "dir", "", "Configuration directory (default: LILAC_HOME or ~/.lilac)")
	root.PersistentFlags().BoolVar(&opts.json, "json", false, "Write machine-readable JSON")
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the lilac version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), struct {
					Version string `json:"version"`
				}{version})
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "lilac", version)
			return err
		},
	})
	group := &cobra.Command{Use: "config", Short: "Inspect reusable configuration preferences"}
	group.AddCommand(newExplain(&opts), newConfigPath(&opts))
	root.AddCommand(group)
	root.AddCommand(newCredential(&opts, secrets.Open))
	root.AddCommand(newInit(&opts), newGateway(&opts))
	root.AddCommand(newProvider(&opts))
	root.AddCommand(newClients(&opts))
	root.AddCommand(newDoctor(&opts))
	return root
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
