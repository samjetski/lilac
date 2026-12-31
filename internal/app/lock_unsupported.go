// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package app

func lockSetup(string) (func(), error) { return nil, ErrSetupLockUnavailable }
