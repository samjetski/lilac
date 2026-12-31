// SPDX-License-Identifier: GPL-3.0-or-later

package targetio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/samjetski/lilac/internal/edit"
)

func python(t *testing.T) string {
	t.Helper()
	name := os.Getenv("LILAC_TEST_PYTHON")
	if name == "" {
		name = os.Getenv("PYTHON")
	}
	if name == "" {
		name = "python3"
	}
	// Explicit overrides never silently fall back or skip. An old default may use
	// the documented development fallback, but a usable 3.10+ is mandatory.
	probe := func(name string) error {
		return exec.Command(name, "-I", "-c", "import sys; sys.exit(0 if sys.version_info >= (3,10) else 1)").Run()
	}
	if err := probe(name); err != nil {
		if os.Getenv("LILAC_TEST_PYTHON") == "" && os.Getenv("PYTHON") == "" && probe("python3.13") == nil {
			return "python3.13"
		}
		t.Fatalf("Python 3.10+ required; set LILAC_TEST_PYTHON or PYTHON: %v", err)
	}
	return name
}
func home(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func read(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func write(t *testing.T, p string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, b, mode); err != nil {
		t.Fatal(err)
	}
}
func run(t *testing.T, py string, r Request) Report {
	t.Helper()
	report, err := Run(context.Background(), py, r)
	if err != nil {
		t.Fatalf("%s: %v", report.Code, err)
	}
	return report
}

func TestHelperSharedMergeFixtures(t *testing.T) {
	py := python(t)
	var cases []struct {
		Name               string
		Input, Patch, Want json.RawMessage
		Changed, Error     bool
	}
	if err := json.Unmarshal(read(t, "../../tests/fixtures/edit/merge.json"), &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			root := home(t)
			path := filepath.Join(root, "client.json")
			input := append(append([]byte(" \n"), tc.Input...), []byte("\n \t")...)
			write(t, path, input, 0o600)
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			r := Request{Version: 1, Root: root, Path: "client.json", Op: "merge", Format: "json", Patch: tc.Patch, ExpectedSHA256: digest(input)}
			report, err := Run(context.Background(), py, r)
			if tc.Error {
				if err == nil || report.Status != "error" {
					t.Fatal("expected structured error")
				}
				if !bytes.Equal(input, read(t, path)) {
					t.Fatal("error changed file")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (report.Status == "applied") != tc.Changed {
				t.Fatalf("report %+v", report)
			}
			got := read(t, path)
			for _, pair := range [][2][]byte{{got, tc.Want}, {tc.Want, got}} {
				check, err := edit.MergeJSON(pair[0], pair[1])
				if err != nil || check.Changed {
					t.Fatalf("semantic mismatch: %s: %v", got, err)
				}
			}
			if report.BeforeSHA256 != digest(input) || report.AfterSHA256 != digest(got) {
				t.Fatal("incorrect report hashes")
			}
			after, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.Changed && (!bytes.Equal(input, got) || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime())) {
				t.Fatal("no-op rewrote file")
			}
			if tc.Changed && os.SameFile(before, after) {
				t.Fatal("write was not atomic replacement")
			}
			r.ExpectedSHA256 = digest(got)
			report = run(t, py, r)
			if report.Status != "noop" {
				t.Fatal("second apply not noop")
			}
		})
	}
}

func TestPreparedJSONCIntegration(t *testing.T) {
	py := python(t)
	root := home(t)
	name := "client's 配置.jsonc"
	path := filepath.Join(root, name)
	b := read(t, "../../tests/fixtures/edit/client.jsonc")
	write(t, path, b, 0o644)
	prepared, err := edit.MergeJSONC(b, []byte(`{"provider":{"endpoint":"https://gateway.example.invalid"}}`))
	if err != nil {
		t.Fatal(err)
	}
	r := Request{Version: 1, Root: root, Path: name, Op: "write_prepared", Format: "jsonc", ExpectedSHA256: digest(b), ContentBase64: base64.StdEncoding.EncodeToString(prepared.Bytes)}
	report := run(t, py, r)
	if report.Status != "applied" || report.Path != name {
		t.Fatalf("%+v", report)
	}
	if !bytes.Equal(read(t, path), prepared.Bytes) {
		t.Fatal("prepared bytes changed")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatal("unprotected write")
	}
	r.ExpectedSHA256 = digest(prepared.Bytes)
	if report = run(t, py, r); report.Status != "noop" {
		t.Fatal("not noop")
	}
	next, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(info, next) || !info.ModTime().Equal(next.ModTime()) {
		t.Fatal("noop rewrote")
	}
	r.ExpectedSHA256 = digest(b)
	if report, err := Run(context.Background(), py, r); err == nil || report.Code != "hash_mismatch" {
		t.Fatal("stale host preparation applied")
	}
	if !bytes.Equal(read(t, path), prepared.Bytes) {
		t.Fatal("stale hash changed file")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".lilac-") && entry.Name() != ".lilac-edit.lock" {
			t.Fatal("leaked staging file")
		}
	}
}

func TestHelperRemovalAndCreation(t *testing.T) {
	py := python(t)
	root := home(t)
	r := Request{Version: 1, Root: root, Path: "settings.json", Op: "remove", Format: "json", Keys: []string{"nested", "remove"}}
	if report := run(t, py, r); report.Status != "noop" || report.AfterSHA256 != "missing" {
		t.Fatalf("%+v", report)
	}
	r.Op = "merge"
	r.Keys = nil
	r.Patch = json.RawMessage(`{"nested":{"remove":null,"keep":9007199254740993}}`)
	r.ExpectedSHA256 = "missing"
	r.Mode = 0o400
	if report := run(t, py, r); report.Status != "applied" {
		t.Fatal(report)
	}
	info, err := os.Stat(filepath.Join(root, r.Path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatal("mode ignored")
	}
	r.Op = "remove"
	r.Patch = nil
	r.Keys = []string{"nested", "remove"}
	r.ExpectedSHA256 = ""
	r.Mode = 0o600
	if report := run(t, py, r); report.Status != "applied" {
		t.Fatal(report)
	}
	got := read(t, filepath.Join(root, r.Path))
	if bytes.Contains(got, []byte("remove")) || !bytes.Contains(got, []byte("9007199254740993")) {
		t.Fatal(string(got))
	}
	if report := run(t, py, r); report.Status != "noop" {
		t.Fatal(report)
	}
}

func TestHelperErrorsAreNonDestructive(t *testing.T) {
	py := python(t)
	for _, tc := range []struct {
		name, content, code string
		change              func(*Request)
		setup               func(*testing.T, string)
	}{
		{"malformed", "{bad secret-data", "invalid_json", nil, nil},
		{"duplicate", `{"x":1,"x":2}`, "duplicate_key", nil, nil},
		{"nan", `{"x":NaN}`, "invalid_json", nil, nil},
		{"unreadable", `{}`, "permission_denied", nil, func(t *testing.T, p string) {
			if err := os.Chmod(p, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{"stale", `{}`, "hash_mismatch", func(r *Request) { r.ExpectedSHA256 = strings.Repeat("0", 64) }, nil},
		{"version", `{}`, "unsupported_version", func(r *Request) { r.Version = 99 }, nil},
		{"deferred-jsonc", `{}`, "deferred_jsonc_unsupported", func(r *Request) { r.Format = "jsonc" }, nil},
		{"traversal", `{}`, "unsafe_path", func(r *Request) { r.Path = "../outside.json" }, nil},
		{"absolute", `{}`, "unsafe_path", func(r *Request) { r.Path = "/outside.json" }, nil},
		{"missing-parent", `{}`, "parent_missing", func(r *Request) { r.Path = "absent/file.json" }, nil},
		{"mode", `{}`, "unsafe_mode", func(r *Request) { r.Mode = 0o644 }, nil},
		{"prepared-prehash", `{}`, "prehash_required", func(r *Request) { r.Op = "write_prepared"; r.Patch = nil; r.ContentBase64 = "e30=" }, nil},
		{"bad-base64", `{}`, "invalid_content", func(r *Request) {
			r.Op = "write_prepared"
			r.Patch = nil
			r.ExpectedSHA256 = digest([]byte(`{}`))
			r.ContentBase64 = "!"
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := home(t)
			path := filepath.Join(root, "settings.json")
			write(t, path, []byte(tc.content), 0o600)
			r := Request{Version: 1, Root: root, Path: "settings.json", Op: "merge", Format: "json", Patch: json.RawMessage(`{"new":1}`)}
			if tc.change != nil {
				tc.change(&r)
			}
			if tc.setup != nil {
				tc.setup(t, path)
			}
			report, err := Run(context.Background(), py, r)
			if err == nil || report.Code != tc.code {
				t.Fatalf("want %s: %+v %v", tc.code, report, err)
			}
			if strings.Contains(err.Error(), "secret-data") {
				t.Fatal("secret leaked")
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if string(read(t, path)) != tc.content {
				t.Fatal("error changed target")
			}
		})
	}
}

func TestHelperSymlinkAndHardlinkProtection(t *testing.T) {
	py := python(t)
	for _, kind := range []string{"leaf", "parent", "root", "hardlink", "lock"} {
		t.Run(kind, func(t *testing.T) {
			root := home(t)
			outside := home(t)
			victim := filepath.Join(outside, "file.json")
			write(t, victim, []byte(`{"keep":true}`), 0o600)
			r := Request{Version: 1, Root: root, Path: "file.json", Op: "merge", Format: "json", Patch: json.RawMessage(`{"keep":false}`)}
			var err error
			switch kind {
			case "leaf":
				err = os.Symlink(victim, filepath.Join(root, r.Path))
			case "parent":
				err = os.Symlink(outside, filepath.Join(root, "linked"))
				r.Path = "linked/file.json"
			case "root":
				err = os.Symlink(outside, filepath.Join(root, "linked"))
				r.Root = filepath.Join(root, "linked")
			case "hardlink":
				err = os.Link(victim, filepath.Join(root, r.Path))
			case "lock":
				err = os.Symlink(victim, filepath.Join(root, ".lilac-edit.lock"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if report, err := Run(context.Background(), py, r); err == nil || report.Status != "error" {
				t.Fatalf("unsafe %s accepted", kind)
			}
			if string(read(t, victim)) != `{"keep":true}` {
				t.Fatal("modified external file")
			}
		})
	}
}

func TestConcurrentHelpersSerialize(t *testing.T) {
	py := python(t)
	root := home(t)
	input := []byte(`{}`)
	write(t, filepath.Join(root, "file.json"), input, 0o600)
	var wg sync.WaitGroup
	results := make(chan Report, 2)
	for _, patch := range []string{`{"a":1}`, `{"b":2}`} {
		wg.Add(1)
		go func(patch string) {
			defer wg.Done()
			report, _ := Run(context.Background(), py, Request{Version: 1, Root: root, Path: "file.json", Op: "merge", Format: "json", Patch: json.RawMessage(patch), ExpectedSHA256: digest(input)})
			results <- report
		}(patch)
	}
	wg.Wait()
	close(results)
	applied, stale := 0, 0
	for r := range results {
		t.Logf("concurrent result: %+v", r)
		if r.Status == "applied" {
			applied++
		}
		if r.Code == "hash_mismatch" {
			stale++
		}
	}
	if applied != 1 || stale != 1 {
		t.Fatalf("applied=%d stale=%d", applied, stale)
	}
}

func TestRawProtocolRejectsDuplicateFields(t *testing.T) {
	py := python(t)
	cmd := exec.Command(py, "-I", "-c", Helper)
	cmd.Stdin = strings.NewReader(`{"version":1,"version":1}`)
	out, err := cmd.Output()
	if err == nil {
		t.Fatal("accepted duplicate request")
	}
	var report Report
	if err := json.Unmarshal(out, &report); err != nil || report.Code != "duplicate_key" {
		t.Fatalf("%s", out)
	}
}

func TestWriteFailureCleansStaging(t *testing.T) {
	py := python(t)
	root := home(t)
	path := filepath.Join(root, "file.json")
	input := []byte(`{"keep":true}`)
	write(t, path, input, 0o600)
	request := Request{Version: 1, Root: root, Path: "file.json", Op: "merge", Format: "json", Patch: json.RawMessage(`{"new":1}`)}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	// Inject a replace failure at the filesystem boundary after real staging.
	// No fault-injection interface is exposed by the production protocol.
	script := strings.Replace(Helper, `if __name__ == "__main__":`, `if False:`, 1) + `
def denied(*args, **kwargs):
    raise PermissionError()
os.replace = denied
sys.exit(main())
`
	cmd := exec.Command(py, "-I", "-c", script)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err == nil {
		t.Fatal("injected failure accepted")
	}
	var report Report
	if err := json.Unmarshal(out, &report); err != nil || report.Code != "permission_denied" {
		t.Fatalf("%s", out)
	}
	if !bytes.Equal(read(t, path), input) {
		t.Fatal("replace failure modified original")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("staging not cleaned: %v", entries)
	}
}

func TestHelperRejectsOldPython(t *testing.T) {
	py := python(t)
	// Exercise the version gate without depending on an installed old interpreter.
	cmd := exec.Command(py, "-I", "-c", "import sys; sys.version_info = (3,9,0)\n"+Helper)
	cmd.Stdin = strings.NewReader(`{}`)
	out, err := cmd.Output()
	if err == nil {
		t.Fatal("old Python accepted")
	}
	var report Report
	if err := json.Unmarshal(out, &report); err != nil || report.Code != "python_3_10_required" {
		t.Fatalf("%s", out)
	}
}
