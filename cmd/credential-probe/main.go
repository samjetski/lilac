// SPDX-License-Identifier: GPL-3.0-or-later

// credential-probe exercises generated credentials only. Native writes are opt-in.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"github.com/samjetski/lilac/internal/secrets"
	"os"
	"sync"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string) (err error) {
	if len(args) == 0 {
		return errors.New("usage: credential-probe doctor|probe [--memory | --isolated-keychain | --allow-real-store-writes] [--reads 100] [--concurrency 8]")
	}
	mode := args[0]
	if mode != "doctor" && mode != "probe" {
		return errors.New("expected doctor or probe")
	}
	fs := flag.NewFlagSet("credential-probe", flag.ContinueOnError)
	memory := fs.Bool("memory", false, "use hermetic in-memory store")
	isolated := fs.Bool("isolated-keychain", false, "create and delete a dedicated macOS keychain; never use login items")
	parent := fs.String("isolated-parent", os.TempDir(), "existing absolute parent for isolated keychain")
	allow := fs.Bool("allow-real-store-writes", false, "permit generated test entries in the native host store")
	reads := fs.Int("reads", 100, "warm read count (1..10000)")
	concurrency := fs.Int("concurrency", 8, "concurrent readers (1..64)")
	if e := fs.Parse(args[1:]); e != nil {
		return e
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *reads < 1 || *reads > 10000 || *concurrency < 1 || *concurrency > 64 {
		return errors.New("probe count out of range")
	}
	if *isolated && (*memory || *allow || mode != "probe") {
		return errors.New("--isolated-keychain requires probe and cannot combine with --memory or --allow-real-store-writes")
	}
	if mode == "probe" && !*memory && !*allow && !*isolated {
		return errors.New("native writes require --allow-real-store-writes; use an isolated OS session")
	}
	var store secrets.Store
	var fixture secrets.Isolated
	if *isolated {
		fixture, err = secrets.OpenIsolated(*parent)
		if err != nil {
			return err
		}
		defer func() {
			e := fixture.Close()
			err = errors.Join(err, e)
			if e == nil {
				fmt.Println("isolated keychain deleted; default/search-list metadata unchanged; UI setting restored")
			}
		}()
		store = fixture
		fmt.Println("isolated keychain created; default/search-list metadata unchanged; UI disabled")
	} else if *memory {
		store = secrets.NewMemory()
	} else {
		store, err = secrets.Open()
		if err != nil {
			return err
		}
	}
	var id [16]byte
	if _, e := rand.Read(id[:]); e != nil {
		return errors.New("random source unavailable")
	}
	ref := secrets.Ref{Service: "lilac.credential-probe." + hex.EncodeToString(id[:]), Account: "generated-test"}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	start := time.Now()
	_, e := store.Get(ctx, ref)
	if !errors.Is(e, secrets.ErrNotFound) {
		if e == nil {
			return errors.New("unexpected probe reference collision")
		}
		return e
	}
	fmt.Printf("missing lookup: %s\n", time.Since(start))
	if mode == "doctor" {
		fmt.Println("native lookup completed without a prompt; writes and existing-item authorization unverified")
		return nil
	}
	// Install cleanup before attempting a write: timeouts can have ambiguous outcomes.
	defer func() {
		cleanup, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		e := store.Delete(cleanup, ref)
		if e != nil && !errors.Is(e, secrets.ErrNotFound) {
			err = errors.Join(err, fmt.Errorf("probe cleanup failed (%s/%s): %w", ref.Service, ref.Account, e))
		}
	}()
	value := make([]byte, 32)
	if _, e = rand.Read(value); e != nil {
		return errors.New("random source unavailable")
	}
	if e = store.Put(ctx, ref, value); e != nil {
		return e
	}
	read := func(s secrets.Store) error {
		got, e := s.Get(ctx, ref)
		if e != nil {
			return e
		}
		if !bytes.Equal(got, value) {
			return errors.New("probe value mismatch")
		}
		return nil
	}
	// Reopen excludes an in-process store cache, but does not flush OS caches.
	start = time.Now()
	cold := store
	if fixture != nil {
		if e = fixture.Reopen(); e != nil {
			return e
		}
	} else if !*memory {
		cold, e = secrets.Open()
		if e != nil {
			return e
		}
	}
	if e = read(cold); e != nil {
		return e
	}
	fmt.Printf("first read after reopen (OS caches retained): %s\n", time.Since(start))
	start = time.Now()
	for i := 0; i < *reads; i++ {
		if e = read(store); e != nil {
			return e
		}
	}
	fmt.Printf("warm: reads=%d total=%s mean=%s\n", *reads, time.Since(start), time.Since(start)/time.Duration(*reads))
	start = time.Now()
	var wg sync.WaitGroup
	results := make(chan error, *concurrency)
	for i := 0; i < *concurrency; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- read(store) }()
	}
	wg.Wait()
	close(results)
	for e := range results {
		if e != nil {
			return e
		}
	}
	fmt.Printf("concurrent: readers=%d total=%s\n", *concurrency, time.Since(start))
	if fixture != nil {
		if e = fixture.Lock(); e != nil {
			return e
		}
		start = time.Now()
		got, lockedErr := store.Get(ctx, ref)
		elapsed := time.Since(start)
		// Recover even if the locked-read assertion fails, so item cleanup can run.
		if e = fixture.Unlock(); e != nil {
			return e
		}
		if len(got) != 0 || !errors.Is(lockedErr, secrets.ErrLocked) {
			return errors.New("isolated locked read did not return ErrLocked without a value")
		}
		fmt.Printf("locked read: ErrLocked in %s; no value returned\n", elapsed)
		if e = read(store); e != nil {
			return e
		}
		fmt.Println("isolated unlock recovery verified")
	}
	value = []byte("generated-replacement")
	if e = store.Put(ctx, ref, value); e != nil {
		return e
	}
	if e = read(store); e != nil {
		return e
	}
	if e = store.Delete(ctx, ref); e != nil {
		return e
	}
	if _, e = store.Get(ctx, ref); !errors.Is(e, secrets.ErrNotFound) {
		return errors.New("deleted probe item still present or lookup failed")
	}
	if e = store.Delete(ctx, ref); !errors.Is(e, secrets.ErrNotFound) {
		return errors.New("missing delete contract failed")
	}
	fmt.Println("put/get/replacement/delete/missing verified; generated entry removed")
	return nil
}
