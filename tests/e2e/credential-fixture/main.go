// SPDX-License-Identifier: GPL-3.0-or-later

//go:build e2e

// Explicit fixture provisioning only; never linked into the production CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
)

type registryAPI struct {
	initialise func(context.Context, string) error
	change     func(context.Context, string, string, registry.Active) error
	read       func(context.Context, string, string) (registry.Active, error)
	revoke     func(context.Context, string, string) error
}

func put(ctx context.Context, r registryAPI, s secrets.Store, path, binding string, a registry.Active, token []byte) error {
	if len(token) == 0 || !utf8.Valid(token) || strings.ContainsFunc(string(token), func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return errors.New("invalid token")
	}
	if err := r.initialise(ctx, path); err != nil {
		return errors.New("registry initialisation failed")
	}
	// Refuse replacement: rollback must never delete a pre-existing value.
	if _, err := s.Get(ctx, a.Ref); !errors.Is(err, secrets.ErrNotFound) {
		return errors.New("reference exists or store unavailable")
	}
	if err := s.Put(ctx, a.Ref, token); err != nil {
		return errors.New("secret write failed")
	}
	if err := r.change(ctx, path, binding, a); err != nil {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.Delete(cleanup, a.Ref); err != nil {
			return errors.New("publication and secret rollback failed; exact reference cleanup required")
		}
		return errors.New("publication failed; new secret rolled back")
	}
	return nil
}

func remove(ctx context.Context, r registryAPI, s secrets.Store, path, binding string, a registry.Active) error {
	active, err := r.read(ctx, path, binding)
	if err != nil && !errors.Is(err, registry.ErrMissing) && !errors.Is(err, registry.ErrRevoked) {
		return errors.New("registry read failed")
	}
	if err == nil && active.Ref == a.Ref {
		if active.KeyID != a.KeyID {
			return errors.New("active key identity mismatch")
		}
		if err := r.revoke(ctx, path, binding); err != nil {
			return errors.New("revocation failed")
		}
	}
	if err := s.Delete(ctx, a.Ref); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return errors.New("secret deletion failed")
	}
	return nil
}

func run(args []string, in io.Reader) error {
	if len(args) == 0 || (args[0] != "put" && args[0] != "delete" && args[0] != "revoke") {
		return errors.New("expected put, delete, or revoke")
	}
	f := flag.NewFlagSet("credential-fixture", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("dir", "", "explicit absolute state directory")
	binding := f.String("binding", "", "fixture binding")
	key := f.String("key-id", "", "fixture key identity")
	service := f.String("service", "", "fixture service")
	account := f.String("account", "", "fixture account")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !filepath.IsAbs(*dir) {
		return errors.New("invalid fixture flags")
	}
	for _, v := range []string{*binding, *key, *service, *account} {
		if !strings.HasPrefix(v, "lilac-e2e-") || len(v) <= len("lilac-e2e-") {
			return errors.New("all identities require lilac-e2e- namespace")
		}
	}
	a := registry.Active{KeyID: *key, Ref: secrets.Ref{Service: *service, Account: *account}}
	if a.Ref.Validate() != nil || (secrets.Ref{Service: *binding, Account: *key}).Validate() != nil {
		return errors.New("invalid fixture identity")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := registryAPI{registry.Initialise, registry.ChangeActive, registry.ReadActive, registry.Revoke}
	path := filepath.Join(*dir, registry.Filename)
	if args[0] == "revoke" {
		if r.revoke(ctx, path, *binding) != nil {
			return errors.New("revocation failed")
		}
		return nil
	}
	s, err := secrets.Open()
	if err != nil {
		return errors.New("native store unavailable")
	}
	if args[0] == "delete" {
		return remove(ctx, r, s, path, *binding, a)
	}
	token, err := io.ReadAll(io.LimitReader(in, 65537))
	defer clear(token)
	if err != nil || len(token) > 65536 {
		return errors.New("token input failed")
	}
	return put(ctx, r, s, path, *binding, a, token)
}

func main() {
	if err := run(os.Args[1:], os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
