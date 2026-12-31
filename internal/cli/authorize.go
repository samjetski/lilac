// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/spf13/cobra"
)

var errAuthorizeTimeout = errors.New("credential authorization timed out or canceled; a pending native system dialog cannot be canceled by the CLI")

func newAuthorize(opts *options, authorizeFunc func(context.Context, secrets.Ref) error, allowUIguard func() error) *cobra.Command {
	var binding string
	var all bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use: "authorize", Short: "Authorize an existing credential from a local desktop terminal",
		Long: "Authorize an existing binding through native system UI after an upgrade. Choose Always Allow to permit future background callbacks; Allow Once authorizes only this process. Any password is entered only in the system dialog. If no binding exists yet, unlock the system keychain and retry the original operation.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("all") && !all {
				return errors.New("--all must be true when selected")
			}
			if !all && (secrets.Ref{Service: binding, Account: "binding"}).Validate() != nil {
				return errors.New("--binding ID or --all is required; if no binding exists, unlock the system keychain and retry the original operation")
			}
			if timeout <= 0 || timeout > 10*time.Minute {
				return errors.New("authorization timeout must be greater than zero and at most 10m")
			}
			if err := allowUIguard(); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			if all {
				return authorizeAll(ctx, cmd, opts, authorizeFunc)
			}
			directory, supplied := opts.directory, cmd.Flags().Changed("dir")
			done := make(chan error, 1)
			go func() {
				path, err := configPath(directory, supplied)
				if err != nil {
					done <- errors.New("cannot resolve credential configuration directory")
					return
				}
				active, err := registry.ReadActive(ctx, filepath.Join(filepath.Dir(path), registry.Filename), binding)
				if err != nil {
					done <- errors.New("no active credential binding is available; if no binding exists, unlock the system keychain and retry the original operation")
					return
				}
				if err := ctx.Err(); err != nil {
					done <- err
					return
				}
				done <- authorizeFunc(ctx, active.Ref)
			}()
			select {
			case <-ctx.Done():
				return errAuthorizeTimeout
			case err := <-done:
				if ctx.Err() != nil {
					return errAuthorizeTimeout
				}
				if err != nil {
					if errors.Is(err, secrets.ErrAuthorizationUnsupported) {
						return secrets.ErrAuthorizationUnsupported
					}
					return secrets.SafeStoreError(err)
				}
				if opts.json {
					return writeJSON(cmd.OutOrStdout(), struct {
						Status    string `json:"status"`
						BindingID string `json:"binding_id"`
					}{"authorized", binding})
				}
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "Credential authorized.")
				return err
			}
		},
	}
	cmd.Flags().StringVar(&binding, "binding", "", "Existing stable credential binding ID")
	cmd.Flags().BoolVar(&all, "all", false, "Authorize every active binding in this configuration directory")
	cmd.MarkFlagsMutuallyExclusive("binding", "all")
	cmd.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "Foreground authorization deadline (at most 10m; cannot dismiss native UI)")
	return cmd
}
