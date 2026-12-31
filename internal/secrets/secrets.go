// SPDX-License-Identifier: GPL-3.0-or-later

// Package secrets provides non-interactive host credential storage.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// SecurityStatusError carries only a numeric macOS status, never native error
// text, credential data or references. Unclassified codes match ErrUnavailable.
type SecurityStatusError struct {
	Code int
	kind error
}

func (e *SecurityStatusError) Error() string {
	return fmt.Sprintf("%s (macOS Security status %d)", e.Unwrap(), e.Code)
}
func (e *SecurityStatusError) Unwrap() error {
	if e.kind != nil {
		return e.kind
	}
	return ErrUnavailable
}

// SafeStoreError strips arbitrary backend/wrapper text before reporting a failure.
func SafeStoreError(err error) error {
	var status *SecurityStatusError
	if errors.As(err, &status) {
		return &SecurityStatusError{Code: status.Code, kind: status.kind}
	}
	for _, known := range []error{ErrLocked, ErrNotFound, ErrUnavailable, ErrInvalidRef, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return known
		}
	}
	return ErrUnavailable
}

type Ref struct {
	Service string
	Account string
}
type Store interface {
	Get(context.Context, Ref) ([]byte, error)
	Put(context.Context, Ref, []byte) error
	Delete(context.Context, Ref) error
}

var (
	ErrNotFound    = errors.New("credential not found")
	ErrLocked      = errors.New("credential store requires foreground unlock or authorization")
	ErrUnavailable = errors.New("credential store unavailable")
	ErrInvalidRef  = errors.New("invalid credential reference")
)

// Validate rejects empty, control-containing, invalid UTF-8 and oversized names.
// References are metadata, never credential values; errors never echo inputs.
func (r Ref) Validate() error {
	for _, s := range []string{r.Service, r.Account} {
		if strings.TrimSpace(s) == "" || len(s) > 1024 || !utf8.ValidString(s) {
			return ErrInvalidRef
		}
		for _, c := range s {
			if unicode.IsControl(c) {
				return ErrInvalidRef
			}
		}
	}
	return nil
}
func check(ctx context.Context, r Ref) error {
	if err := r.Validate(); err != nil {
		return err
	}
	return ctx.Err()
}

// Memory is a portable, concurrency-safe test store. It is never an Open fallback.
type Memory struct {
	mu      sync.Mutex
	values  map[Ref][]byte
	failure error
}

func NewMemory() *Memory { return &Memory{values: make(map[Ref][]byte)} }

// SetFailure injects a store-wide failure; nil restores normal operation.
func (s *Memory) SetFailure(err error) { s.mu.Lock(); defer s.mu.Unlock(); s.failure = err }
func (s *Memory) Get(ctx context.Context, r Ref) ([]byte, error) {
	if e := check(ctx, r); e != nil {
		return nil, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return nil, s.failure
	}
	v, ok := s.values[r]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte{}, v...), nil
}
func (s *Memory) Put(ctx context.Context, r Ref, v []byte) error {
	if e := check(ctx, r); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	s.values[r] = append([]byte{}, v...)
	return nil
}

// Delete returns ErrNotFound if the reference does not exist.
func (s *Memory) Delete(ctx context.Context, r Ref) error {
	if e := check(ctx, r); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	if _, ok := s.values[r]; !ok {
		return ErrNotFound
	}
	delete(s.values, r)
	return nil
}
