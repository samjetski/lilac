// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"path/filepath"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/spf13/cobra"
)

var errCredentialTimeout = errors.New("credential callback timed out or canceled")

func newCredential(opts *options, openStore func() (secrets.Store, error)) *cobra.Command {
	group := &cobra.Command{Use: "credential", Short: "Resolve host credential references"}
	var binding string
	var instance string
	var nonInteractive bool
	var timeout time.Duration
	get := &cobra.Command{
		Use: "get", Short: "Read a binding's active credential without interaction", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.json {
				return errors.New("credential get does not support --json")
			}
			if !nonInteractive {
				return errors.New("credential get requires --non-interactive")
			}
			if (secrets.Ref{Service: binding, Account: "binding"}).Validate() != nil {
				return errors.New("invalid credential binding ID")
			}
			if timeout <= 0 || timeout > 30*time.Second {
				return errors.New("credential timeout must be greater than zero and at most 30s")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			if cmd.Flags().Changed("sbx-instance") {
				dir, e := clientDir(cmd, opts)
				if e != nil {
					return e
				}
				rec, e := registry.GetClient(ctx, filepath.Join(dir, registry.Filename), binding)
				if e != nil || instance == "" || rec.Kind != "sbx" || rec.TargetIdentity != instance {
					return registry.ErrTargetChanged
				}
				if e := sandbox.CheckCallback(ctx, rec.Target, instance, dir); e != nil {
					return registry.ErrTargetChanged
				}
			}
			type result struct {
				value []byte
				err   error
			}
			done := make(chan result) // worker never writes stdout, including after cancellation
			go func() {
				value, err := readCredential(ctx, opts.directory, cmd.Flags().Changed("dir"), binding, openStore)
				select {
				case done <- result{value, err}:
				case <-ctx.Done():
					clear(value)
				}
			}()
			select {
			case <-ctx.Done():
				return errCredentialTimeout
			case r := <-done:
				defer clear(r.value)
				if ctx.Err() != nil {
					return errCredentialTimeout
				}
				if r.err != nil {
					return r.err
				}
				if _, err := cmd.OutOrStdout().Write(r.value); err != nil {
					return errors.New("cannot write credential output")
				}
				return nil
			}
		},
	}
	get.Flags().StringVar(&binding, "binding", "", "Stable credential binding ID")
	get.Flags().StringVar(&instance, "sbx-instance", "", "Require this recorded sandbox incarnation")
	get.Flags().BoolVar(&nonInteractive, "non-interactive", false, "Require non-interactive credential retrieval")
	get.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "Callback deadline (greater than zero, at most 30s)")
	group.AddCommand(get)
	group.AddCommand(newAuthorize(opts, secrets.Authorize, secrets.CheckAuthorizationDesktop))
	return group
}

func readCredential(ctx context.Context, directory string, supplied bool, binding string, openStore func() (secrets.Store, error)) ([]byte, error) {
	path, err := configPath(directory, supplied)
	if err != nil {
		return nil, errors.New("cannot resolve credential configuration directory")
	}
	a, err := registry.ReadActive(ctx, filepath.Join(filepath.Dir(path), registry.Filename), binding)
	if err != nil {
		return nil, err
	}
	s, err := openStore()
	if err != nil {
		return nil, secrets.SafeStoreError(err)
	}
	v, err := s.Get(ctx, a.Ref)
	if err != nil {
		clear(v)
		return nil, secrets.SafeStoreError(err)
	}
	if len(v) == 0 || !utf8.Valid(v) {
		clear(v)
		return nil, errors.New("credential is not a valid token")
	}
	for _, c := range string(v) {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			clear(v)
			return nil, errors.New("credential is not a valid token")
		}
	}
	return v, nil
}
