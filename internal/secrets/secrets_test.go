// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
)

func TestMemoryContract(t *testing.T) {
	s := NewMemory()
	ctx := context.Background()
	r := Ref{"installation/gateway", "stable-key"}
	if _, e := s.Get(ctx, r); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	input := []byte{0, 255, 1}
	if e := s.Put(ctx, r, input); e != nil {
		t.Fatal(e)
	}
	input[0] = 9
	got, e := s.Get(ctx, r)
	if e != nil || !bytes.Equal(got, []byte{0, 255, 1}) {
		t.Fatal("input aliased or binary changed")
	}
	got[0] = 8
	got, _ = s.Get(ctx, r)
	if got[0] != 0 {
		t.Fatal("output aliased")
	}
	if e = s.Put(ctx, r, nil); e != nil {
		t.Fatal(e)
	}
	got, e = s.Get(ctx, r)
	if e != nil || len(got) != 0 {
		t.Fatal("empty value must exist")
	}
	other := Ref{r.Service, "other"}
	if _, e = s.Get(ctx, other); !errors.Is(e, ErrNotFound) {
		t.Fatal("account collision")
	}
	if e = s.Delete(ctx, r); e != nil {
		t.Fatal(e)
	}
	if e = s.Delete(ctx, r); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
}
func TestValidationAndFailures(t *testing.T) {
	s := NewMemory()
	ctx := context.Background()
	for _, r := range []Ref{{}, {" ", "a"}, {"a", "b\x00c"}, {"a", string([]byte{255})}} {
		if _, e := s.Get(ctx, r); !errors.Is(e, ErrInvalidRef) {
			t.Fatal(e)
		}
		if e := s.Put(ctx, r, []byte("never-print-this")); !errors.Is(e, ErrInvalidRef) {
			t.Fatal(e)
		}
		if e := s.Delete(ctx, r); !errors.Is(e, ErrInvalidRef) {
			t.Fatal(e)
		}
	}
	r := Ref{"s", "a"}
	for _, failure := range []error{ErrLocked, ErrUnavailable} {
		s.SetFailure(failure)
		if v, e := s.Get(ctx, r); v != nil || !errors.Is(e, failure) {
			t.Fatal("failure contract")
		}
		if e := s.Put(ctx, r, nil); !errors.Is(e, failure) {
			t.Fatal(e)
		}
		if e := s.Delete(ctx, r); !errors.Is(e, failure) {
			t.Fatal(e)
		}
	}
	s.SetFailure(nil)
	c, cancel := context.WithCancel(ctx)
	cancel()
	if e := s.Put(c, r, nil); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if _, e := s.Get(ctx, r); !errors.Is(e, ErrNotFound) {
		t.Fatal("canceled put mutated state")
	}
}
func TestMemoryConcurrent(t *testing.T) {
	s := NewMemory()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := Ref{"s", "a"}
			for j := 0; j < 50; j++ {
				_ = s.Put(context.Background(), r, []byte("test"))
				_, _ = s.Get(context.Background(), r)
			}
		}()
	}
	wg.Wait()
}
