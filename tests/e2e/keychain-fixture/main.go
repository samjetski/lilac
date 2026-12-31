// SPDX-License-Identifier: GPL-3.0-or-later

//go:build e2e

// A standalone, explicitly invoked fixture; never linked into the CLI.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
)

const prefix = "lilac-e2e-keychain-"

type response struct {
	OK               bool   `json:"ok"`
	Code             string `json:"code,omitempty"`
	OSStatus         *int   `json:"os_status,omitempty"`
	DefaultUnchanged *bool  `json:"default_unchanged,omitempty"`
	SearchRestored   *bool  `json:"search_restored,omitempty"`
	Keychain         string `json:"keychain,omitempty"`
	Dir              string `json:"dir,omitempty"`
	Binding          string `json:"binding,omitempty"`
	Service          string `json:"service,omitempty"`
	Account          string `json:"account,omitempty"`
	SHA256           string `json:"sha256,omitempty"`
	Password         string `json:"password,omitempty"`
}

func failure(code string) response { return response{Code: code} }
func digest(b []byte) string       { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// The directory name is a marker, not authentication. The same-user desktop
// driver owns this private directory and must keep it stable for the run.
func validRoot(root string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !strings.HasPrefix(filepath.Base(root), prefix) || len(filepath.Base(root)) <= len(prefix) {
		return false
	}
	p, err := filepath.EvalSymlinks(root)
	if err != nil || p != root {
		return false
	}
	s, err := os.Stat(root)
	if err != nil || !s.IsDir() || s.Mode().Perm()&0077 != 0 {
		return false
	}
	st, ok := s.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

func validRead(path, service, account string) bool {
	if filepath.Base(path) != "fixture.keychain-db" || !validRoot(filepath.Dir(path)) || path != filepath.Join(filepath.Dir(path), "fixture.keychain-db") || account != "generated" {
		return false
	}
	id := strings.TrimPrefix(service, prefix)
	u, err := uuid.Parse(id)
	if err != nil || service != prefix+u.String() {
		return false
	}
	s, err := os.Lstat(path)
	if err != nil || !s.Mode().IsRegular() {
		return false
	}
	st, ok := s.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && s.Mode().Perm()&0077 == 0
}

type fixture interface{ command(string) response }
type passwordVerifier interface{ checkPassword([]byte) response }

func dispatch(line []byte, f fixture) response {
	defer clear(line)
	var req struct {
		Op       string          `json:"op"`
		Password json.RawMessage `json:"password"`
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	err := d.Decode(&req)
	defer clear(req.Password)
	if err != nil || d.Decode(new(any)) != io.EOF {
		return failure("invalid_request")
	}
	if req.Op == "check-password" {
		// A present JSON string is required; null is not an empty password.
		var password string
		if len(req.Password) == 0 || req.Password[0] != '"' || json.Unmarshal(req.Password, &password) != nil {
			return failure("invalid_request")
		}
		b := []byte(password)
		password = ""
		defer clear(b)
		if verifier, ok := f.(passwordVerifier); ok {
			return verifier.checkPassword(b)
		}
		return failure("unsupported")
	}
	if req.Password != nil {
		return failure("invalid_request")
	}
	switch req.Op {
	case "lock", "unlock", "status", "cleanup":
		return f.command(req.Op)
	}
	return failure("invalid_request")
}

type config struct {
	root, reader, service string
	password, token       []byte
}
type nativeAPI struct {
	create func(config) (fixture, response)
	read   func(string, string, string, bool) response
}

// Serving remains serialized, including signal cleanup: no Security call races
// another controller call. The scanner goroutine never touches fixture state.
func serve(ctx context.Context, in io.Reader, out io.Writer, f fixture) (exit int) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		if !f.command("cleanup").OK {
			exit = 1
		}
	}()
	lines := make(chan []byte)
	scanError := make(chan error, 1)
	go func() {
		var scanErr error
		defer func() { scanError <- scanErr; close(lines) }()
		s := bufio.NewScanner(in)
		buffer := make([]byte, 4096)
		defer clear(buffer)
		s.Buffer(buffer, 4096)
		for s.Scan() {
			b := append([]byte(nil), s.Bytes()...)
			clear(s.Bytes())
			select {
			case lines <- b:
			case <-ctx.Done():
				clear(b)
				return
			}
		}
		scanErr = s.Err()
	}()
	enc := json.NewEncoder(out)
	for {
		select {
		case <-ctx.Done():
			return 0
		case line, ok := <-lines:
			if !ok {
				if err := <-scanError; err != nil {
					_ = enc.Encode(failure("invalid_request"))
					return 1
				}
				return 0
			}
			r := dispatch(line, f)
			if enc.Encode(r) != nil {
				return 1
			}
		}
	}
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer, api nativeAPI) int {
	emit := func(r response) int {
		_ = json.NewEncoder(out).Encode(r)
		if r.OK {
			return 0
		}
		return 1
	}
	if len(args) == 0 {
		return emit(failure("invalid_flags"))
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	switch args[0] {
	case "read":
		path := f.String("keychain", "", "fixture path")
		service := f.String("service", "", "fixture service")
		account := f.String("account", "", "fixture account")
		ui := f.Bool("allow-ui", false, "permit desktop approval in this worker only")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 || !validRead(*path, *service, *account) {
			r := failure("invalid_reference")
			zero := 0
			r.OSStatus = &zero
			return emit(r)
		}
		return emit(api.read(*path, *service, *account, *ui))
	case "controller":
		root := f.String("root", "", "precreated private canonical fixture root")
		reader := f.String("reader", "", "production reader executable")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 || !validRoot(*root) {
			return emit(failure("invalid_root"))
		}
		p, err := filepath.EvalSymlinks(*reader)
		s, statErr := os.Stat(*reader)
		if err != nil || p != *reader || !filepath.IsAbs(*reader) || statErr != nil || !s.Mode().IsRegular() || s.Mode().Perm()&0111 == 0 {
			return emit(failure("invalid_reader"))
		}
		entries, err := os.ReadDir(*root)
		if err != nil || len(entries) != 0 {
			return emit(failure("root_not_empty"))
		}
		random := make([]byte, 64)
		if _, err := rand.Read(random); err != nil {
			return emit(failure("random_failed"))
		}
		password, token := []byte(hex.EncodeToString(random[:32])), []byte(hex.EncodeToString(random[32:]))
		clear(random)
		defer clear(password)
		defer clear(token)
		service := prefix + uuid.NewString()
		fx, result := api.create(config{*root, *reader, service, password, token})
		if fx != nil {
			defer fx.command("cleanup")
		}
		if !result.OK {
			return emit(result)
		}
		state := filepath.Join(*root, "state")
		path := filepath.Join(state, registry.Filename)
		binding := service
		if registry.Initialise(ctx, path) != nil || registry.ChangeActive(ctx, path, binding, registry.Active{KeyID: service, Ref: secrets.Ref{Service: service, Account: "generated"}}) != nil {
			return emit(failure("registry_failed"))
		}
		result.Keychain, result.Dir, result.Binding = filepath.Join(*root, "fixture.keychain-db"), state, binding
		result.Service, result.Account, result.SHA256, result.Password = service, "generated", digest(token), string(password)
		if json.NewEncoder(out).Encode(result) != nil {
			return 1
		}
		result.Password = ""
		clear(token)
		clear(password) // The native fixture retains its own unlock-only copy.
		return serve(ctx, in, out, fx)
	default:
		return emit(failure("invalid_flags"))
	}
}

func main() {
	ctx := context.Background()
	if len(os.Args) > 1 && os.Args[1] == "controller" {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
		defer stop()
	}
	// Workers retain normal signal termination so the desktop driver can bound
	// a pending native approval dialog with its subprocess timeout.
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, platformAPI()))
}
