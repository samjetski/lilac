// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
)

func newConfigPath(opts *options) *cobra.Command {
	return &cobra.Command{
		Use: "path", Short: "Print editable configuration file paths, whether or not they exist",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := gatewayDir(cmd, opts)
			if err != nil {
				return err
			}
			paths := struct {
				Preferences string `json:"preferences"`
				LiteLLM     string `json:"litellm"`
				Compose     string `json:"compose"`
				Environment string `json:"environment"`
			}{
				filepath.Join(dir, "lilac.yaml"),
				filepath.Join(dir, "litellm-config.yaml"),
				filepath.Join(dir, "docker-compose.yml"),
				filepath.Join(dir, ".env"),
			}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), paths)
			}
			for _, path := range []string{paths.Preferences, paths.LiteLLM, paths.Compose, paths.Environment} {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), path); err != nil {
					return err
				}
			}
			return nil
		},
	}
}
