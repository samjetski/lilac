// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/samjetski/lilac/internal/app"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/spf13/cobra"
)

type refreshOptions struct {
	bindings                               []string
	all, apply, local                      bool
	ssh                                    string
	model, agent, sshConfig, probe, python string
}

type refreshResult struct {
	Binding string                  `json:"binding"`
	Target  string                  `json:"target"`
	Client  string                  `json:"client"`
	Status  string                  `json:"status"`
	Changes []client.MetadataChange `json:"changes,omitempty"`
	Reason  string                  `json:"reason,omitempty"`
}

func newClientRefresh(o *options, d clientDependencies) *cobra.Command {
	var f refreshOptions
	c := &cobra.Command{Use: "refresh --model ALIAS (--binding ID | --local | --ssh NAME | --all)", Short: "Preview or apply gateway model metadata to known client bindings", Args: cobra.NoArgs}
	c.Flags().StringVar(&f.model, "model", "", "Configured public model alias to refresh")
	c.Flags().StringArrayVar(&f.bindings, "binding", nil, "Recorded binding ID (repeatable)")
	c.Flags().BoolVar(&f.all, "all", false, "Select all recorded bindings")
	c.Flags().BoolVar(&f.local, "local", false, "Select existing bindings on this host")
	c.Flags().StringVar(&f.ssh, "ssh", "", "Select existing bindings for this SSH target")
	c.Flags().BoolVar(&f.apply, "apply", false, "Apply changed metadata; the default is a read-only preview")
	c.Flags().StringVar(&f.agent, "client", "", "Limit selection to claude or opencode")
	c.Flags().StringVar(&f.probe, "probe-url", "", "Override the controller-visible gateway URL")
	c.Flags().StringVar(&f.sshConfig, "ssh-config", "", "SSH configuration for SSH targets")
	c.Flags().StringVar(&f.python, "target-python", "", "Override the recorded target interpreter")
	c.MarkFlagsMutuallyExclusive("all", "binding", "local", "ssh")
	c.RunE = func(c *cobra.Command, _ []string) error {
		if f.model == "" || !f.all && !f.local && f.ssh == "" && len(f.bindings) == 0 {
			return errors.New("select --model and a binding, target or --all")
		}
		if f.agent != "" && f.agent != "claude" && f.agent != "opencode" {
			return errors.New("invalid --client")
		}
		dir, err := clientDir(c, o)
		if err != nil {
			return err
		}
		service := app.Service{Dir: dir}
		rows, err := service.List(c.Context())
		if err != nil {
			return err
		}
		selected := []registry.ClientRecord{}
		for _, row := range rows {
			match := f.all || slices.Contains(f.bindings, row.ID) || f.local && row.Kind == "local" || f.ssh != "" && row.Kind == "ssh" && row.Target == f.ssh
			if match && (f.agent == "" || f.agent == row.Client) {
				selected = append(selected, row)
			}
		}
		for _, id := range f.bindings {
			if !slices.ContainsFunc(selected, func(r registry.ClientRecord) bool { return r.ID == id }) {
				return errors.New("binding is unknown or outside the selected client filter")
			}
		}
		if len(selected) == 0 {
			return errors.New("no matching bindings")
		}
		data, err := os.ReadFile(filepath.Join(dir, "lilac.yaml"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("preferences unavailable")
		}
		cache := map[string]gateway.Catalogue{}
		results := make([]refreshResult, 0, len(selected))
		failed := false
		for _, row := range selected {
			r := refreshResult{Binding: row.ID, Target: row.Kind + ":" + row.Target, Client: row.Client}
			switch {
			case row.Status != "succeeded":
				r.Status, r.Reason = "skipped", "binding is not active"
			default:
				ctx, cancel := context.WithTimeout(c.Context(), 90*time.Second)
				r.Changes, err = refreshBinding(ctx, service, d, row, data, f, cache)
				cancel()
				switch {
				case err != nil:
					r.Status, r.Reason = "failed", err.Error()
				case row.Kind == "sbx":
					r.Status, r.Reason = "kit_unchanged", "compared the captured kit, not live guest settings"
					if len(r.Changes) > 0 {
						r.Status, r.Reason = "kit_rebuild", "prepare a replacement kit to deliver the changed metadata"
						if f.apply {
							failed = true
						}
					}
				case len(r.Changes) == 0:
					r.Status = "unchanged"
				case f.apply:
					r.Status = "applied"
				default:
					r.Status = "planned"
				}
			}
			if r.Status == "failed" || r.Status == "skipped" && !f.all {
				failed = true
			}
			results = append(results, r)
		}
		if o.json {
			if err := writeJSON(c.OutOrStdout(), map[string]any{"model": f.model, "apply": f.apply, "results": results}); err != nil {
				return err
			}
		} else {
			for _, r := range results {
				fmt.Fprintf(c.OutOrStdout(), "%s %s %s: %s %s\n", r.Binding, r.Target, r.Client, r.Status, r.Reason)
				for _, change := range r.Changes {
					previous, _ := json.Marshal(change.Before)
					value, _ := json.Marshal(change.Value)
					fmt.Fprintf(c.OutOrStdout(), "  %s: %s → %s\n", change.Field, previous, value)
				}
			}
		}
		if failed {
			return errors.New("one or more selected bindings could not be refreshed")
		}
		return nil
	}
	return c
}

func refreshBinding(ctx context.Context, s app.Service, d clientDependencies, row registry.ClientRecord, data []byte, f refreshOptions, cache map[string]gateway.Catalogue) ([]client.MetadataChange, error) {
	p, err := targetPrefs(data, row)
	if err != nil {
		return nil, errors.New("invalid binding preferences")
	}
	probe, _ := p.Values["probe_url"].(string)
	var kit sandbox.Kit
	if row.Kind == "sbx" {
		kit, err = sandbox.Load(s.Dir, row.ID)
		if err != nil || kit.Client != row.Client || kit.Gateway != row.GatewayURL || kit.Name != row.Target {
			return nil, errors.New("prepared kit does not match recorded binding")
		}
		probe = kit.Probe
	}
	if f.probe != "" {
		probe = f.probe
	}
	if probe == "" {
		probe, err = d.url(s.Dir)
		if err != nil {
			return nil, errors.New("gateway probe URL unavailable")
		}
	}
	cat, ok := cache[probe]
	if !ok {
		key, err := d.masterKey(s.Dir)
		if err != nil {
			return nil, errors.New("gateway master key unavailable")
		}
		gw, err := d.gateway(probe, key)
		if err != nil {
			return nil, errors.New("invalid gateway probe URL")
		}
		cat, err = gw.Catalogue(ctx)
		if err != nil {
			return nil, errors.New("gateway catalogue unavailable")
		}
		cache[probe] = cat
	}
	if row.Kind == "sbx" {
		if !cat.CanRefresh(row.Client, f.model) {
			return nil, errors.New("gateway metadata incomplete; kit preserved")
		}
		return kit.PreviewRefresh(s.Dir, f.model, cat)
	}
	python := row.TargetPython
	if python == "" {
		python, _ = p.Values["python"].(string)
	}
	if f.python != "" {
		python = f.python
	}
	t := client.Target{Kind: row.Kind, Name: row.Target, Python: python, ExpectedIdentity: row.TargetIdentity, ExpectedUser: row.User}
	if row.Kind == "ssh" {
		t.SSHConfig = f.sshConfig
	}
	tr, err := d.transport(t)
	if err != nil {
		return nil, errors.New("invalid target transport")
	}
	return s.Refresh(ctx, tr, row, f.model, cat, f.apply)
}
