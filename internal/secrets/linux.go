// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package secrets

func Open() (Store, error) { return secretService{}, nil }
