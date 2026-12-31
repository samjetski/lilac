// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/samjetski/lilac/internal/app"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/spf13/cobra"
)

func prepareSandbox(ctx context.Context, c *cobra.Command, service app.Service, name, agent, resource, probe string, prefs client.PlanOptions, dry, quiet, jsonMode bool) error {
	catalogue, err := service.Gateway.Catalogue(ctx)
	if err != nil {
		return errors.New("gateway catalogue unavailable")
	}
	prefs.Models = catalogue.Models
	k, err := sandbox.Prepare(ctx, service.Dir, name, agent, resource, probe, prefs, dry)
	if err != nil {
		return err
	}
	status := "prepared"
	if dry {
		status = "planned"
	}
	out := c.OutOrStdout()
	if jsonMode {
		return writeJSON(out, map[string]any{"status": status, "kit": k, "dry_run": dry, "verified": false})
	}
	if quiet {
		return nil
	}
	fmt.Fprintf(out, "Sandbox: %s  Status: %s  Model: %s\n", name, status, k.Model)
	for _, f := range k.Files {
		fmt.Fprintln(out, "Guest file:", f)
	}
	if !dry {
		fmt.Fprintln(out, "Review and merge the host credential binding:", filepath.Join(k.Path(service.Dir), "credential-binding.json"))
		fmt.Fprintf(out, "sbx create --name %s --kit '%s' %s\n", name, strings.ReplaceAll(filepath.Join(k.Path(service.Dir), "kit"), "'", "'\\''"), agent)
		fmt.Fprintf(out, "lilac --dir '%s' client setup %s --sbx %s --activate-kit %s\n", strings.ReplaceAll(service.Dir, "'", "'\\''"), agent, name, k.ID)
	}
	return nil
}
