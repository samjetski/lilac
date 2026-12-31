// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !darwin || !cgo

package secrets

func OpenIsolated(parent string) (Isolated, error) { return nil, ErrUnavailable }
