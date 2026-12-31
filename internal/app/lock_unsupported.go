//go:build !linux && !darwin

package app

func lockSetup(string) (func(), error) { return nil, ErrSetupLockUnavailable }
