//go:build !darwin || !cgo

package secrets

import "context"

func consoleUser() bool                          { return false }
func setupForeground() bool                      { return false }
func authorizeNative(context.Context, Ref) error { return ErrAuthorizationUnsupported }
