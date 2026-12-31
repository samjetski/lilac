//go:build linux

package secrets

func Open() (Store, error) { return secretService{}, nil }
