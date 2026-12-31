// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"

	"github.com/samjetski/lilac/internal/gateway"
	"github.com/spf13/cobra"
)

func openBrowser(ctx context.Context, url string) error {
	var executable string
	switch runtime.GOOS {
	case "darwin":
		executable = "open"
	case "linux":
		executable = "xdg-open"
	default:
		return errors.New("browser opening is supported on macOS and Linux")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, url)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("could not launch browser with %s; open %s manually", executable, url)
	}
	return nil
}

func newGatewayOpen(opts *options, launch func(context.Context, string) error) *cobra.Command {
	return &cobra.Command{
		Use: "open", Short: "Open the local LiteLLM dashboard in your default browser",
		Long: "Open the local LiteLLM /ui dashboard using the configured gateway port. Does not start the gateway or sign you in.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := gatewayDir(cmd, opts)
			if err != nil {
				return err
			}
			base, err := gateway.URL(dir)
			if err != nil {
				return err
			}
			url := base + "/ui"
			if err := launch(cmd.Context(), url); err != nil {
				return err
			}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), struct {
					URL string `json:"url"`
				}{url})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Opened", url)
			return err
		},
	}
}
