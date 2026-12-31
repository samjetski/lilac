// SPDX-License-Identifier: GPL-3.0-or-later

//go:build (!darwin && !linux) || (darwin && !cgo)

package secrets

func Open() (Store, error) { return nil, ErrUnavailable }
