// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/samjetski/lilac/internal/config"
	"github.com/spf13/cobra"
)

type explanation struct {
	SchemaVersion int    `json:"schema_version"`
	ConfigPath    string `json:"config_path"`
	ConfigExists  bool   `json:"config_exists"`
	config.Resolution
}

func newExplain(opts *options) *cobra.Command {
	var client, ssh, sbx, gatewayURL, probeURL string
	var local bool
	cmd := &cobra.Command{
		Use:   "explain",
		Short: "Show effective preferences and their origins without contacting a target",
		Long: "Resolve selector preferences and explicit URL overrides without contacting a target, " +
			"reading source directories, or writing any files. --sbx takes a sandbox name, not a workspace path.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			target := config.Target{Kind: "local"}
			switch {
			case cmd.Flags().Changed("local"):
				if !local {
					return errors.New("--local must be true when selected")
				}
			case cmd.Flags().Changed("ssh"):
				target = config.Target{Kind: "ssh", Name: ssh}
			case cmd.Flags().Changed("sbx"):
				target = config.Target{Kind: "sbx", Name: sbx}
			}
			path, err := configPath(opts.directory, cmd.Flags().Changed("dir"))
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			exists := err == nil
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("read preferences: %w", err)
			}
			resolved, err := config.Resolve(data, target, client)
			if err != nil {
				// Parser diagnostics can contain the original document, including
				// secrets accidentally placed in a preferences file.
				return fmt.Errorf("cannot resolve preferences for %s: check the client, target and YAML schema", path)
			}
			for _, override := range []struct{ flag, field, value string }{
				{"gateway-url", "gateway_url", gatewayURL},
				{"probe-url", "probe_url", probeURL},
			} {
				if cmd.Flags().Changed(override.flag) {
					if override.value == "" {
						return fmt.Errorf("--%s must not be empty", override.flag)
					}
					source := "--" + override.flag
					resolved.Values[override.field] = override.value
					resolved.Origins[override.field] = source
					resolved.Trace = append(resolved.Trace, config.Contribution{
						Field: override.field, Value: override.value, Source: source, Operation: "set",
					})
				}
			}
			redactURLs(&resolved)
			report := explanation{1, path, exists, resolved}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), report)
			}
			return printExplanation(cmd, report)
		},
	}
	cmd.Flags().StringVar(&client, "client", "", "Client to configure (claude or opencode)")
	cmd.Flags().BoolVar(&local, "local", false, "Resolve preferences for this host")
	cmd.Flags().StringVar(&ssh, "ssh", "", "SSH target name")
	cmd.Flags().StringVar(&sbx, "sbx", "", "Sandbox name")
	cmd.Flags().StringVar(&gatewayURL, "gateway-url", "", "Override the target-visible gateway URL")
	cmd.Flags().StringVar(&probeURL, "probe-url", "", "Override the host probe URL")
	_ = cmd.MarkFlagRequired("client")
	cmd.MarkFlagsOneRequired("local", "ssh", "sbx")
	cmd.MarkFlagsMutuallyExclusive("local", "ssh", "sbx")
	return cmd
}

func configPath(explicit string, supplied bool) (string, error) {
	directory := explicit
	if supplied && directory == "" {
		return "", errors.New("--dir must not be empty")
	}
	if !supplied {
		directory = os.Getenv("LILAC_HOME")
		if directory == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("locate home directory: %w", err)
			}
			directory = filepath.Join(home, ".lilac")
		}
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, "lilac.yaml"), nil
}

func redactURLs(r *config.Resolution) {
	for _, field := range []string{"gateway_url", "probe_url"} {
		if value, ok := r.Values[field].(string); ok {
			r.Values[field] = displayURL(value)
		}
		for i := range r.Trace {
			if r.Trace[i].Field == field {
				if value, ok := r.Trace[i].Value.(string); ok {
					r.Trace[i].Value = displayURL(value)
				}
			}
		}
	}
}

func displayURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "[redacted invalid URL]"
	}
	if u.User != nil {
		u.User = url.User("REDACTED")
	}
	if u.RawQuery != "" {
		u.RawQuery = "REDACTED"
	}
	if u.Fragment != "" {
		u.Fragment = "REDACTED"
	}
	return u.String()
}

func printExplanation(cmd *cobra.Command, r explanation) error {
	w := cmd.OutOrStdout()
	var b strings.Builder
	fmt.Fprintf(&b, "Config: %s", r.ConfigPath)
	if !r.ConfigExists {
		b.WriteString(" (absent; using empty preferences)")
	}
	fmt.Fprintf(&b, "\nClient: %s\nTarget: %s", r.Client, r.Target.Kind)
	if r.Target.Name != "" {
		fmt.Fprintf(&b, ":%s", r.Target.Name)
	}
	fmt.Fprintf(&b, "\nSelectors: %s\n", strings.Join(r.Selectors, " -> "))
	keys := make([]string, 0, len(r.Values))
	for key := range r.Values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(&b, "%s: %v (from %s)\n", key, r.Values[key], r.Origins[key])
	}
	if len(r.Trace) > 0 {
		b.WriteString("Contributions:\n")
		for _, c := range r.Trace {
			fmt.Fprintf(&b, "  %s %s: %v (from %s)\n", c.Operation, c.Field, c.Value, c.Source)
		}
	}
	_, err := fmt.Fprint(w, b.String())
	return err
}
