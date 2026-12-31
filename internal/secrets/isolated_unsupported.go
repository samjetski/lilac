//go:build !darwin || !cgo

package secrets

func OpenIsolated(parent string) (Isolated, error) { return nil, ErrUnavailable }
