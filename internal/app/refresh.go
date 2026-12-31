// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"

	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
)

// Refresh only writes the recorded settings file. It deliberately needs no
// credential store or gateway mutation API and never advances last_verified.
func (s Service) Refresh(ctx context.Context, t client.Transport, row registry.ClientRecord, alias string, cat gateway.Catalogue, apply bool) ([]client.MetadataChange, error) {
	if apply {
		unlock, err := lockSetup(s.Dir)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	current, err := s.Inspect(ctx, row.ID)
	if err != nil || current != row || current.Status != "succeeded" {
		return nil, errors.New("binding is no longer active or changed; preview again")
	}
	if row.Kind != "ssh" && row.Kind != "local" || !path.IsAbs(row.SettingsPath) {
		return nil, errors.New("not a local or SSH settings binding")
	}
	if !cat.CanRefresh(row.Client, alias) {
		return nil, errors.New("gateway metadata incomplete; settings preserved")
	}
	obs, err := t.Observe(ctx)
	if err != nil {
		return nil, errors.New("target observation failed")
	}
	if row.TargetIdentity == "" || row.User == "" || obs.Identity != row.TargetIdentity || obs.User != row.User || obs.Home != row.Home {
		return nil, ErrTargetChanged
	}
	before, exists, err := t.Read(ctx, row.SettingsPath)
	if err != nil || !exists {
		return nil, errors.New("recorded settings unavailable")
	}
	after, changes, err := client.RefreshModel(before, row.Client, row.SettingsPath, row.GatewayURL, alias, cat.Models)
	if err != nil {
		return nil, fmt.Errorf("cannot refresh model metadata: %w", err)
	}
	if apply && !bytes.Equal(before, after) {
		if err = t.Apply(ctx, row.SettingsPath, after, fmt.Sprintf("%x", sha256.Sum256(before)), 0600); err != nil {
			return changes, errors.New("settings write not confirmed; preview again before retrying")
		}
		actual, exists, err := t.Read(ctx, row.SettingsPath)
		if err != nil || !exists || !bytes.Equal(actual, after) {
			return changes, errors.New("settings readback did not match; preview again before retrying")
		}
	}
	return changes, nil
}
