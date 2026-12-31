//go:build (!darwin && !linux) || (darwin && !cgo)

package secrets

func Open() (Store, error) { return nil, ErrUnavailable }
