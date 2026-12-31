// SPDX-License-Identifier: GPL-3.0-or-later

//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/registry"
)

// These tests never invoke platformAPI, Security, or a production reader.
type fakeFixture struct {
	ops       []string
	closed    bool
	cleanupOK bool
}

func (f *fakeFixture) command(op string) response {
	f.ops = append(f.ops, op)
	if op == "cleanup" {
		f.closed = true
		return response{OK: f.cleanupOK}
	}
	if f.closed {
		return failure("closed")
	}
	return response{OK: true}
}

func privateRoot(t *testing.T) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(parent, prefix+"test")
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReferenceValidation(t *testing.T) {
	root := privateRoot(t)
	path := filepath.Join(root, "fixture.keychain-db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	service := prefix + "12345678-1234-4234-8234-123456789abc"
	if !validRead(path, service, "generated") {
		t.Fatal("valid fixture rejected")
	}
	for _, tc := range [][3]string{
		{path, "login", "generated"}, {path, prefix + "not-a-uuid", "generated"},
		{path, service + "\x00", "generated"}, {path, service, "other"},
		{filepath.Join(root, "login.keychain-db"), service, "generated"},
		{root + "/./fixture.keychain-db", service, "generated"},
		{"fixture.keychain-db", service, "generated"},
	} {
		if validRead(tc[0], tc[1], tc[2]) {
			t.Fatalf("accepted unsafe reference %q", tc)
		}
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if validRead(path, service, "generated") {
		t.Fatal("accepted public root")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(root), prefix+"alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if validRead(filepath.Join(alias, "fixture.keychain-db"), service, "generated") {
		t.Fatal("accepted symlink root")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "target"), path); err != nil {
		t.Fatal(err)
	}
	if validRead(path, service, "generated") {
		t.Fatal("accepted symlink keychain")
	}
}

func TestControllerProtocolAndRegistry(t *testing.T) {
	root := privateRoot(t)
	reader := filepath.Join(filepath.Dir(root), "reader")
	if err := os.WriteFile(reader, []byte("fake executable"), 0700); err != nil {
		t.Fatal(err)
	}
	f := &fakeFixture{cleanupOK: true}
	var token, password []byte
	var tokenDigest string
	api := nativeAPI{create: func(c config) (fixture, response) {
		if c.reader != reader || c.root != root || len(c.token) != 64 || len(c.password) != 64 || bytes.Equal(c.token, c.password) {
			t.Fatal("bad provisioning")
		}
		token, password, tokenDigest = c.token, c.password, digest(c.token)
		return f, response{OK: true}
	}}
	var out bytes.Buffer
	input := "{\"op\":\"lock\"}\n{\"op\":\"unlock\"}\n{\"op\":\"status\"}\n{\"op\":\"cleanup\"}\n{\"op\":\"cleanup\"}\n"
	if run(context.Background(), []string{"controller", "--root", root, "--reader", reader}, strings.NewReader(input), &out, api) != 0 {
		t.Fatal("controller failed")
	}
	var initial response
	d := json.NewDecoder(&out)
	if err := d.Decode(&initial); err != nil {
		t.Fatal(err)
	}
	if !initial.OK || initial.Dir != filepath.Join(root, "state") || initial.Keychain != filepath.Join(root, "fixture.keychain-db") || initial.SHA256 != tokenDigest || len(initial.Password) != 64 || initial.Account != "generated" {
		t.Fatalf("bad initial metadata: ok=%v", initial.OK)
	}
	a, err := registry.ReadActive(context.Background(), filepath.Join(initial.Dir, registry.Filename), initial.Binding)
	if err != nil || a.Ref.Service != initial.Service || a.Ref.Account != initial.Account {
		t.Fatalf("registry reference: %v", err)
	}
	for range 5 {
		var r response
		if err := d.Decode(&r); err != nil || !r.OK || r.Password != "" || r.SHA256 != "" {
			t.Fatal("bad command response")
		}
	}
	if d.Decode(new(any)) != io.EOF {
		t.Fatal("extra output")
	}
	if !f.closed || !reflect.DeepEqual(f.ops[:5], []string{"lock", "unlock", "status", "cleanup", "cleanup"}) {
		t.Fatal(f.ops)
	}
	if !bytes.Equal(token, make([]byte, len(token))) || !bytes.Equal(password, make([]byte, len(password))) {
		t.Fatal("secret buffers retained")
	}
}

func TestMalformedProtocolAndCleanup(t *testing.T) {
	for _, input := range []string{"not-json\n", "{\"op\":\"lock\",\"extra\":1}\n", "{\"op\":\"delete\"}\n", "{\"op\":\"lock\"} {}\n", strings.Repeat("x", 5000) + "\n"} {
		f := &fakeFixture{cleanupOK: true}
		var out bytes.Buffer
		serve(context.Background(), strings.NewReader(input), &out, f)
		var r response
		if json.Unmarshal(out.Bytes(), &r) != nil || r.OK || r.Code != "invalid_request" || !reflect.DeepEqual(f.ops, []string{"cleanup"}) {
			t.Fatalf("unexpected response/operations: %s %v", out.String(), f.ops)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeFixture{cleanupOK: true}
	serve(ctx, strings.NewReader(""), io.Discard, f)
	if !f.closed {
		t.Fatal("signal cancellation did not clean up")
	}
	f = &fakeFixture{}
	if serve(context.Background(), strings.NewReader(""), io.Discard, f) != 1 {
		t.Fatal("cleanup failure lost")
	}
}

type verifyingFixture struct {
	fakeFixture
	provided [][]byte
	seen     []string
}

func (f *verifyingFixture) checkPassword(p []byte) response {
	f.provided = append(f.provided, p)
	f.seen = append(f.seen, string(p))
	if f.closed {
		return failure("closed")
	}
	n, unchanged, restored := 0, true, false
	r := response{OK: true, OSStatus: &n, DefaultUnchanged: &unchanged, SearchRestored: &restored}
	if string(p) != "memory-password" {
		r.OK, r.Code, n = false, "auth_failed", -25293
	}
	return r
}

func TestPasswordProtocol(t *testing.T) {
	f := &verifyingFixture{fakeFixture: fakeFixture{cleanupOK: true}}
	input := `{"op":"check-password","password":"clearly-wrong-password"}
{"op":"check-password","password":"memory-password"}
{"op":"check-password","password":""}
{"op":"cleanup"}
{"op":"check-password","password":"memory-password"}
`
	var out bytes.Buffer
	if serve(context.Background(), strings.NewReader(input), &out, f) != 0 {
		t.Fatal("serve failed")
	}
	if strings.Contains(out.String(), "password") || !reflect.DeepEqual(f.seen, []string{"clearly-wrong-password", "memory-password", "", "memory-password"}) {
		t.Fatal("password dispatch/redaction failed")
	}
	d := json.NewDecoder(&out)
	for i, code := range []string{"auth_failed", "", "auth_failed", "", "closed"} {
		var r response
		if d.Decode(&r) != nil || r.OK != (code == "") || r.Code != code {
			t.Fatal("unexpected verification response")
		}
		if i < 3 && (r.OSStatus == nil || r.DefaultUnchanged == nil || !*r.DefaultUnchanged || r.SearchRestored == nil || *r.SearchRestored) {
			t.Fatal("metadata lost")
		}
	}
	for _, p := range f.provided {
		if !bytes.Equal(p, make([]byte, len(p))) {
			t.Fatal("request bytes retained")
		}
	}
	if !reflect.DeepEqual(f.ops, []string{"cleanup", "cleanup"}) {
		t.Fatal("cleanup changed")
	}
}

func TestPasswordInvalidFields(t *testing.T) {
	inputs := []string{
		`{"op":"check-password"}`, `{"op":"check-password","password":null}`,
		`{"op":"check-password","password":42}`, `{"op":"check-password","password":[]}`,
		`{"op":"check-password","password":"secret","extra":true}`,
		`{"op":"check-password","password":"secret"} {}`,
	}
	for _, op := range []string{"lock", "unlock", "status", "cleanup"} {
		for _, value := range []string{`"secret"`, `null`, `""`} {
			inputs = append(inputs, `{"op":"`+op+`","password":`+value+`}`)
		}
	}
	for _, input := range inputs {
		f := &verifyingFixture{fakeFixture: fakeFixture{cleanupOK: true}}
		var out bytes.Buffer
		if serve(context.Background(), strings.NewReader(input+"\n"), &out, f) != 0 || out.String() != "{\"ok\":false,\"code\":\"invalid_request\"}\n" || len(f.provided) != 0 || !reflect.DeepEqual(f.ops, []string{"cleanup"}) {
			t.Fatal("invalid fields reached native boundary or leaked")
		}
	}
	line := []byte(`{"op":"check-password","password":"secret"}`)
	if dispatch(line, &fakeFixture{}).Code != "unsupported" || !bytes.Equal(line, make([]byte, len(line))) {
		t.Fatal("optional verifier or request clearing failed")
	}
}

func TestWorkerUIOptInAndRedaction(t *testing.T) {
	root := privateRoot(t)
	path := filepath.Join(root, "fixture.keychain-db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	service := prefix + "12345678-1234-4234-8234-123456789abc"
	for _, ui := range []bool{false, true} {
		called := false
		api := nativeAPI{read: func(p, s, a string, allow bool) response {
			called = true
			if p != path || s != service || a != "generated" || allow != ui {
				t.Fatal("wrong query/interaction policy")
			}
			n := -25293
			if allow {
				n = 0
				return response{OK: true, SHA256: digest([]byte("fixture-token")), OSStatus: &n}
			}
			return response{Code: "auth_failed", OSStatus: &n}
		}}
		args := []string{"read", "--keychain", path, "--service", service, "--account", "generated"}
		if ui {
			args = append(args, "--allow-ui")
		}
		var out bytes.Buffer
		exit := run(context.Background(), args, strings.NewReader(""), &out, api)
		var r response
		if json.Unmarshal(out.Bytes(), &r) != nil || !called || (exit == 0) != ui || r.OK != ui || (r.SHA256 != "") != ui || r.OSStatus == nil || bytes.Contains(out.Bytes(), []byte("fixture-token")) {
			t.Fatal("invalid worker result")
		}
	}
	var out bytes.Buffer
	// Nil callbacks deliberately panic if validation ever reaches native code.
	if run(context.Background(), []string{"read", "--keychain", path, "--service", "login", "--account", "generated", "--allow-ui"}, strings.NewReader(""), &out, nativeAPI{}) != 1 {
		t.Fatal("invalid reference accepted")
	}
}

func TestStartupRejectsExistingRootContents(t *testing.T) {
	root := privateRoot(t)
	reader := filepath.Join(root, "reader")
	if err := os.WriteFile(reader, nil, 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if run(context.Background(), []string{"controller", "--root", root, "--reader", reader}, strings.NewReader(""), &out, nativeAPI{}) != 1 || !strings.Contains(out.String(), "root_not_empty") {
		t.Fatal(out.String())
	}
}

func TestPartialStartupCleanup(t *testing.T) {
	for _, registryFailure := range []bool{false, true} {
		root := privateRoot(t)
		reader := filepath.Join(filepath.Dir(root), "reader")
		if err := os.WriteFile(reader, nil, 0700); err != nil {
			t.Fatal(err)
		}
		f := &fakeFixture{cleanupOK: true}
		api := nativeAPI{create: func(c config) (fixture, response) {
			if registryFailure {
				if err := os.WriteFile(filepath.Join(c.root, "state"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				return f, response{OK: true}
			}
			return f, failure("security_failed")
		}}
		var out bytes.Buffer
		if run(context.Background(), []string{"controller", "--root", root, "--reader", reader}, strings.NewReader(""), &out, api) != 1 || !f.closed {
			t.Fatal("partial startup was not cleaned up")
		}
		var r response
		if json.Unmarshal(out.Bytes(), &r) != nil || r.OK || r.Password != "" || r.SHA256 != "" {
			t.Fatal("startup failure leaked readiness data")
		}
	}
}
