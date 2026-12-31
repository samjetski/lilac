// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/spf13/cobra"
)

type authorizationResult struct {
	BindingID string `json:"binding_id"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
}

func authorizeAll(ctx context.Context, cmd *cobra.Command, opts *options, authorize func(context.Context, secrets.Ref) error) error {
	path, err := configPath(opts.directory, cmd.Flags().Changed("dir"))
	if err != nil {
		return errors.New("cannot resolve credential configuration directory")
	}
	bindings, err := registry.ListActive(ctx, filepath.Join(filepath.Dir(path), registry.Filename))
	if err != nil {
		return errors.New("cannot list active credential bindings")
	}
	report := struct {
		Authorized int                   `json:"authorized"`
		Failed     int                   `json:"failed"`
		Results    []authorizationResult `json:"results"`
	}{Results: []authorizationResult{}}
	// A shared native reference needs only one approval per invocation.
	seen := map[secrets.Ref]error{}
	for _, b := range bindings {
		result := authorizationResult{BindingID: b.ID, Status: "authorized"}
		authErr, cached := seen[b.Ref]
		if ctx.Err() != nil {
			authErr = errAuthorizeTimeout
			result.Status = "not_attempted"
		} else if !cached {
			done := make(chan error, 1)
			go func(ref secrets.Ref) { done <- authorize(ctx, ref) }(b.Ref)
			select {
			case <-ctx.Done():
				authErr = errAuthorizeTimeout
			case authErr = <-done:
				if ctx.Err() != nil {
					authErr = errAuthorizeTimeout
				} else if errors.Is(authErr, secrets.ErrAuthorizationUnsupported) {
					authErr = secrets.ErrAuthorizationUnsupported
				} else if authErr != nil {
					authErr = secrets.SafeStoreError(authErr)
				}
			}
			seen[b.Ref] = authErr
		}
		if authErr != nil {
			if result.Status != "not_attempted" {
				result.Status = "failed"
			}
			result.Error = authErr.Error()
			report.Failed++
		} else {
			report.Authorized++
		}
		report.Results = append(report.Results, result)
		if !opts.json {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Binding %s: %s", b.ID, result.Status); err != nil {
				return err
			}
			if result.Error != "" {
				if _, err := fmt.Fprint(cmd.OutOrStdout(), " — ", result.Error); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout()); err != nil {
				return err
			}
		}
	}
	if opts.json {
		if err := writeJSON(cmd.OutOrStdout(), report); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Bindings: %d authorized, %d failed or not attempted.\n", report.Authorized, report.Failed); err != nil {
		return err
	}
	if report.Failed > 0 {
		return errors.New("some credentials could not be authorized; see per-binding results")
	}
	return nil
}
