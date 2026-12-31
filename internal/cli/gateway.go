// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/samjetski/lilac/internal/gateway"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func gatewayDir(cmd *cobra.Command, opts *options) (string, error) {
	p, err := configPath(opts.directory, cmd.Flags().Changed("dir") || opts.directory != "")
	return filepath.Dir(p), err
}

func gatewayReport(cmd *cobra.Command, opts *options, r gateway.Report) error {
	if opts.json {
		return writeJSON(cmd.OutOrStdout(), r)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Gateway %s: dry_run=%t ready=%t\n", r.Action, r.DryRun, r.Ready); err != nil {
		return err
	}
	for _, f := range r.Files {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "File:", f); err != nil {
			return err
		}
	}
	for _, s := range r.Steps {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), s); err != nil {
			return err
		}
	}
	return nil
}

func newInit(opts *options) *cobra.Command {
	var initOpts gateway.InitOptions
	cmd := &cobra.Command{Use: "init", Short: "Create missing native LiteLLM bootstrap files", Args: cobra.NoArgs}
	cmd.Flags().BoolVar(&initOpts.DryRun, "dry-run", false, "Preview without writing files or generating credentials")
	cmd.Flags().IntVar(&initOpts.Port, "port", 4000, "Gateway loopback port for a new .env")
	cmd.Flags().StringVar(&initOpts.LiteLLMConfig, "litellm-config", "", "Copy native configuration verbatim if the destination is missing")
	cmd.Flags().StringVar(&initOpts.AnthropicModel, "anthropic-model", "", "Seed a missing native config with an Anthropic model (requires ANTHROPIC_API_KEY in gateway .env)")
	cmd.MarkFlagsMutuallyExclusive("litellm-config", "anthropic-model")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		dir, err := gatewayDir(cmd, opts)
		if cmd.Flags().Changed("anthropic-model") && initOpts.AnthropicModel == "" {
			return errors.New("--anthropic-model requires an upstream model ID")
		}
		if err != nil {
			return err
		}
		r, err := gateway.Init(dir, initOpts)
		if err != nil {
			return err
		}
		return gatewayReport(cmd, opts, r)
	}
	return cmd
}

func newGateway(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "gateway", Short: "Manage the local Docker Compose gateway"}
	cmd.AddCommand(newGatewayOpen(opts, openBrowser))
	cmd.AddCommand(newGatewayHTTPS(opts))
	cmd.AddCommand(newGatewayMetadata(opts))
	for _, action := range []string{"start", "status", "reload", "stop", "restart", "apply"} {
		var dryRun, quiet, verbose bool
		timeout := 2 * time.Minute
		sub := &cobra.Command{Use: action, Short: "Gateway " + action, Args: cobra.NoArgs}
		sub.Flags().BoolVarP(&quiet, "quiet", "q", false, "Suppress progress and human success output (errors and JSON remain)")
		sub.Flags().BoolVarP(&verbose, "verbose", "v", false, "Stream raw Docker Compose output to stderr (may contain credentials)")
		sub.MarkFlagsMutuallyExclusive("quiet", "verbose")
		if action == "status" {
			sub.Short = "Probe gateway readiness (not container inventory)"
			sub.Long = "Probe the gateway health readiness endpoint without changing files or containers. The ready field reports HTTP readiness only, not Docker container inventory."
		} else if action != "stop" {
			sub.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "Positive total activation and readiness timeout (for example 10m)")
		}
		if action != "status" {
			sub.Flags().BoolVar(&dryRun, "dry-run", false, "Preview without changing files or containers")
		}
		sub.RunE = func(cmd *cobra.Command, _ []string) error {
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			dir, err := gatewayDir(cmd, opts)
			if err != nil {
				return err
			}
			output := &progressOutput{w: cmd.ErrOrStderr()}
			runtime := gateway.Runtime{Timeout: timeout, Verbose: verbose}
			if verbose {
				runtime.Runner = gateway.ProcessRunner{Output: output}
			}
			var progress *operationProgress
			if !quiet && !dryRun && action != "status" {
				tty := false
				if f, ok := cmd.ErrOrStderr().(*os.File); ok {
					tty = term.IsTerminal(int(f.Fd())) && !verbose
				}
				progress = newProgress(output, tty, "Gateway operation")
				runtime.Progress = progress.phaseChanged
			}
			r, err := runtime.Execute(cmd.Context(), dir, action, dryRun)
			if progress != nil {
				message := ""
				if r.Ready {
					message = "Gateway ready"
				}
				progress.finish(err, message)
			}
			if err != nil {
				return err
			}
			if quiet && !opts.json {
				return nil
			}
			return gatewayReport(cmd, opts, r)
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
