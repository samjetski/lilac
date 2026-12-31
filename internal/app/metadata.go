// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"context"

	"github.com/samjetski/lilac/internal/gateway"
)

func (s Service) RefreshNativeMetadata(ctx context.Context, o gateway.MetadataOptions, apply bool) (gateway.NativeMetadata, error) {
	plan, err := gateway.PlanNativeMetadata(ctx, s.Dir, o)
	if err != nil || !apply {
		return plan, err
	}
	unlock, err := lockSetup(s.Dir)
	if err != nil {
		return plan, err
	}
	defer unlock()
	return plan, plan.Commit(s.Dir)
}
