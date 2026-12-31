// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func tempRoot(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInitPreservesAndDryRun(t *testing.T) {
	dir := filepath.Join(tempRoot(t), "new")
	r, err := Init(dir, InitOptions{DryRun: true})
	if err != nil || len(r.Files) != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("dry run wrote directory")
	}
	source := filepath.Join(tempRoot(t), "native.yaml")
	native := "# preserve comments\nextra: &settings {future: yes}\nunknown: *settings\nmodel_list:\n  - model_name: same\n  - model_name: same\n"
	write(t, source, native)
	if _, err = Init(dir, InitOptions{Port: 4321, LiteLLMConfig: source}); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, n := range []string{".env", "litellm-config.yaml", "docker-compose.yml"} {
		before[n] = read(t, filepath.Join(dir, n))
		st, _ := os.Stat(filepath.Join(dir, n))
		if st.Mode().Perm() != 0600 {
			t.Fatal(st.Mode())
		}
	}
	if before["litellm-config.yaml"] != native {
		t.Fatal("import changed bytes")
	}
	r, err = Init(dir, InitOptions{Port: 9999, LiteLLMConfig: "missing"})
	if err != nil || len(r.Files) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	for n, b := range before {
		if read(t, filepath.Join(dir, n)) != b {
			t.Fatal("rewrote", n)
		}
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0700 {
		t.Fatal(st.Mode())
	}
	env, err := environment(dir)
	if err != nil {
		t.Fatal(err)
	}
	if env["COMPOSE_PROJECT_NAME"] != "lilac-"+env["LILAC_ROOT_ID"] || len(env["LILAC_ROOT_ID"]) != 64 {
		t.Fatal("invalid identity")
	}
	if len(env["LITELLM_SALT_KEY"]) != 64 || env["POSTGRES_PASSWORD"] == env["LITELLM_SALT_KEY"] {
		t.Fatal("invalid credentials")
	}
	u, err := URL(dir)
	if err != nil || u != "http://127.0.0.1:4321" {
		t.Fatal(u, err)
	}
}

func TestInvalidAndUnsafeFiles(t *testing.T) {
	for _, s := range []string{"a: 1\na: 2\n", "a: [", "a: 1\n---\nb: 2\n", "model_list:\n - model_name: x\n   model_name: y\n"} {
		if ValidateNative([]byte(s)) == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	dir := tempRoot(t)
	write(t, filepath.Join(dir, "litellm-config.yaml"), "a: 1\na: 2\n")
	if _, err := Init(dir, InitOptions{}); err == nil {
		t.Fatal("accepted invalid existing file")
	}
	if _, err := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(err) {
		t.Fatal("partial bootstrap on invalid input")
	}
	dir = tempRoot(t)
	target := filepath.Join(tempRoot(t), "target")
	write(t, target, "model_list: []")
	if err := os.Symlink(target, filepath.Join(dir, "litellm-config.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Init(dir, InitOptions{}); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestEnvironmentLiteralAndOverride(t *testing.T) {
	dir := tempRoot(t)
	write(t, filepath.Join(dir, ".env"), "export LITELLM_MASTER_KEY='$(do-not-execute)'\nLITELLM_PORT=4001 # comment\n")
	k, err := MasterKey(dir)
	if err != nil || k != "$(do-not-execute)" {
		t.Fatal(k, err)
	}
	t.Setenv("LITELLM_MASTER_KEY", "override-secret")
	k, err = MasterKey("missing")
	if err != nil || k != "override-secret" {
		t.Fatal(k, err)
	}
}

func TestAPIKeyReuseAndRedaction(t *testing.T) {
	generated := 0
	checks := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			t.Error("secret query")
		}
		want := "Bearer master-secret"
		if r.URL.Path == "/v1/models" {
			want = "Bearer virtual-secret"
			checks++
		}
		if r.Header.Get("Authorization") != want {
			t.Errorf("wrong auth on %s", r.URL.Path)
		}
		var body map[string]any
		if r.Method == "POST" {
			if r.Header.Get("Content-Type") != "application/json" {
				t.Error("content type")
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("body")
			}
		}
		switch r.URL.Path {
		case "/key/generate":
			generated++
			if body["key_alias"] != "binding" || body["models"] != nil {
				t.Error("incorrect key scope")
			}
			meta, _ := body["metadata"].(map[string]any)
			if meta["managed_by"] != "lilac" || meta["binding"] != "binding" {
				t.Error("marker")
			}
			fmt.Fprint(w, `{"key":"virtual-secret","token_id":"opaque-id"}`)
		case "/v1/models":
			fmt.Fprint(w, `{"data":[]}`)
		case "/key/delete":
			if !reflect.DeepEqual(body["keys"], []any{"virtual-secret"}) {
				t.Error("delete body")
			}
			w.WriteHeader(500)
			fmt.Fprint(w, "master-secret virtual-secret upstream-password")
		default:
			t.Error("unexpected endpoint")
		}
	}))
	defer s.Close()
	c, err := NewClient(s.URL, "master-secret")
	if err != nil {
		t.Fatal(err)
	}
	key, err := c.GenerateKey(context.Background(), "binding")
	if err != nil || key.ID != "opaque-id" {
		t.Fatal(key.ID, err)
	}
	for range 2 {
		if err := c.CheckKey(context.Background(), key.Value); err != nil {
			t.Fatal(err)
		}
	}
	if generated != 1 || checks != 2 {
		t.Fatal("key not reusable")
	}
	b, _ := json.Marshal(key)
	if strings.Contains(string(b), "virtual-secret") {
		t.Fatal("key JSON leak")
	}
	err = c.DeleteKey(context.Background(), key.Value)
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "password") {
		t.Fatal("error leak", err)
	}
}

func TestCatalogueAggregation(t *testing.T) {
	missing := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin" {
			t.Error("auth")
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"group"},{"id":"group"},{"id":"unknown"},{"id":"none"},{"id":"partial"}]}`)
			return
		}
		if r.URL.Path != "/model/info" {
			t.Error("path")
		}
		if missing {
			w.WriteHeader(404)
			return
		}
		fmt.Fprint(w, `{"data":[
		{"model_name":"group","model_info":{"max_input_tokens":9000,"supported_clients":["claude","opencode","future"]},"litellm_params":{"api_key":"never-output"}},
		{"model_name":"group","model_info":{"max_input_tokens":4000,"supported_clients":["opencode"]}},
		{"model_name":"none","model_info":{"supported_clients":[]}},
		{"model_name":"partial","model_info":{"max_input_tokens":100}},
		{"model_name":"partial","model_info":{}}
		]}`)
	}))
	defer s.Close()
	c, _ := NewClient(s.URL, "admin")
	out, err := c.Catalogue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Models) != 4 || out.Models[0].ContextTokens != 4000 || !reflect.DeepEqual(out.Models[0].SupportedClients, []string{"opencode"}) {
		t.Fatalf("%+v", out)
	}
	if out.Models[1].SupportedClients != nil || out.Models[2].SupportedClients == nil || len(out.Models[2].SupportedClients) != 0 || out.Models[3].ContextTokens != 0 {
		t.Fatalf("%+v", out)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "never-output") {
		t.Fatal("metadata leak")
	}
	missing = true
	out, err = c.Catalogue(context.Background())
	if err != nil || len(out.Warnings) != 1 || len(out.Models) != 4 {
		t.Fatal(out, err)
	}
}

type fakeRunner struct {
	calls [][]string
	fail  bool
}

func (f *fakeRunner) Run(ctx context.Context, dir, name string, args ...string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("missing deadline")
	}
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.fail {
		return errors.New("raw password secret")
	}
	return nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRuntimeContract(t *testing.T) {
	for action, want := range map[string][][]string{
		"start": {{"up", "-d"}}, "apply": {{"up", "-d"}}, "reload": {{"restart", "--no-deps", "litellm"}}, "stop": {{"down"}}, "restart": {{"down"}, {"up", "-d"}},
	} {
		t.Run(action, func(t *testing.T) {
			dir := tempRoot(t)
			if _, err := Init(dir, InitOptions{}); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "state.db"), "database-sentinel")
			f := &fakeRunner{}
			var phases []string
			rt := Runtime{Runner: f, Timeout: time.Second, HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/health/readiness" {
					t.Error("readiness path")
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})}}
			rt.Progress = func(phase string) { phases = append(phases, phase) }
			if _, err := rt.Execute(context.Background(), dir, action, true); err != nil {
				t.Fatal(err)
			}
			if len(f.calls) != 0 || len(phases) != 0 {
				t.Fatal("dry-run invoked runner")
			}
			if _, err := os.Stat(filepath.Join(dir, "runtime")); !os.IsNotExist(err) {
				t.Fatal("dry-run staged")
			}
			if _, err := rt.Execute(context.Background(), dir, action, false); err != nil {
				t.Fatal(err)
			}
			if len(phases) < 2 || phases[0] != "Validating Compose configuration" {
				t.Fatalf("missing validation progress: %v", phases)
			}
			last := "Waiting for gateway readiness"
			if action == "stop" {
				last = "Stopping gateway containers"
			}
			if phases[len(phases)-1] != last {
				t.Fatalf("wrong final phase: %v", phases)
			}
			env, _ := environment(dir)
			prefix := []string{"docker", "compose", "--project-name", env["COMPOSE_PROJECT_NAME"], "--env-file", ".env", "-f", "docker-compose.yml"}
			all := append([][]string{{"config", "--quiet"}}, want...)
			if len(all) != len(f.calls) {
				t.Fatal(f.calls)
			}
			for i, a := range all {
				expected := append(append([]string{}, prefix...), a...)
				if !reflect.DeepEqual(f.calls[i], expected) {
					t.Fatalf("%v != %v", f.calls[i], expected)
				}
			}
			if read(t, filepath.Join(dir, "state.db")) != "database-sentinel" {
				t.Fatal("database touched")
			}
			if action != "stop" {
				if read(t, filepath.Join(dir, "runtime/config/litellm-config.yaml")) != read(t, filepath.Join(dir, "litellm-config.yaml")) {
					t.Fatal("staging mismatch")
				}
				write(t, filepath.Join(dir, "litellm-config.yaml"), "model_list: []\nfuture: true\n")
				if _, err := rt.Execute(context.Background(), dir, "reload", false); err != nil {
					t.Fatal(err)
				}
				if read(t, filepath.Join(dir, "runtime/config/litellm-config.yaml")) != "model_list: []\nfuture: true\n" {
					t.Fatal("stale staging")
				}
			}
		})
	}
}

func TestStatusReadOnlyAndComposeFailure(t *testing.T) {
	dir := tempRoot(t)
	if _, err := Init(dir, InitOptions{}); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{fail: true}
	rt := Runtime{Runner: f, HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("secret") })}}
	r, err := rt.Execute(context.Background(), dir, "status", false)
	if err != nil || r.Ready || len(f.calls) != 0 {
		t.Fatal(r, err)
	}
	if _, err = os.Stat(filepath.Join(dir, "runtime")); !os.IsNotExist(err) {
		t.Fatal("status wrote staging")
	}
	_, err = rt.Execute(context.Background(), dir, "start", false)
	if err == nil || strings.Contains(err.Error(), "raw password") {
		t.Fatal(err)
	}
	if len(f.calls) != 1 {
		t.Fatal("activated after failed validation")
	}
	if _, err = os.Stat(filepath.Join(dir, "runtime")); !os.IsNotExist(err) {
		t.Fatal("staged despite validation failure")
	}
}

func TestHTTPBoundaries(t *testing.T) {
	for _, raw := range []string{"http://user:secret@example.test", "http://example.test?key=secret", "file:///secret", "http://example.test#secret"} {
		if _, err := NewClient(raw, "admin"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe URL accepted or disclosed", err)
		}
	}
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer source.Close()
	c, _ := NewClient(source.URL, "admin-secret")
	if err := c.CheckKey(context.Background(), "virtual-secret"); err == nil || redirected {
		t.Fatal("credential redirect followed")
	}
	c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("unbounded HTTP request")
		}
		return nil, errors.New("admin-secret virtual-secret transport detail")
	})}
	if err := c.CheckKey(context.Background(), "virtual-secret"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("transport error disclosed", err)
	}
}

func TestCataloguePublicMetadataAndRestrictions(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"vectors"},{"id":"mixed"},{"id":"custom"},{"id":"invalid"},{"id":"null"},{"id":"unrestricted"}]}`)
			return
		}
		fmt.Fprint(w, `{"data":[
		{"model_name":"vectors","model_info":{"mode":"embedding","display_name":"Vector search","description":"Public description"},"litellm_params":{"description":"secret-description","display_name":"secret-label","api_key":"secret-key"}},
		{"model_name":"mixed","model_info":{"mode":"chat","display_name":"A","description":"A"}},
		{"model_name":"mixed","model_info":{"mode":"embedding","display_name":"B","description":"B"}},
		{"model_name":"mixed","model_info":{"mode":"chat"}},
		{"model_name":"custom","model_info":{"supported_clients":"future-agent"}},
		{"model_name":"custom","model_info":{"supported_clients":["future-agent","other-agent"]}},
		{"model_name":"invalid","model_info":{"supported_clients":["claude",42]}},
		{"model_name":"invalid","model_info":{}},
		{"model_name":"null","model_info":{"supported_clients":null}},
		{"model_name":"unrestricted","model_info":{}}
		]}`)
	}))
	defer s.Close()
	c, _ := NewClient(s.URL, "admin")
	out, err := c.Catalogue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Models) != 6 {
		t.Fatal(out)
	}
	v := out.Models[0]
	if v.Mode != "embedding" || v.Label != "Vector search" || v.Description != "Public description" {
		t.Fatal(v)
	}
	m := out.Models[1]
	if m.Mode != "" || m.Label != "" || m.Description != "" || m.SupportedClients == nil || len(m.SupportedClients) != 0 {
		t.Fatal(m)
	}
	if !reflect.DeepEqual(out.Models[2].SupportedClients, []string{"future-agent"}) {
		t.Fatal(out.Models[2])
	}
	for _, m := range out.Models[3:5] {
		if m.SupportedClients == nil || len(m.SupportedClients) != 0 {
			t.Fatal("invalid restriction failed open", m)
		}
	}
	if out.Models[5].SupportedClients != nil || len(out.Warnings) < 3 {
		t.Fatal(out)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "secret-") {
		t.Fatal("private params leaked")
	}
}

func TestSupportedMetadata(t *testing.T) {
	for _, raw := range []string{`null`, `42`, `{}`, `true`, `""`, `"two clients"`, `["claude",null]`, `["claude",false]`, `[""]`} {
		got, valid := supported(json.RawMessage(raw))
		if valid || got == nil || len(got) != 0 {
			t.Fatalf("%s failed open: %v %t", raw, got, valid)
		}
	}
	got, valid := supported(json.RawMessage(`["future","future","other"]`))
	if !valid || !reflect.DeepEqual(got, []string{"future", "other"}) {
		t.Fatal(got, valid)
	}
}

func TestGenerateKeyRejectsMalformedTokens(t *testing.T) {
	for _, token := range []string{"", "sk-secret value", " sk-secret", "sk-secret\t", "sk-secret\nvalue", "sk-secret\x00", "sk-secret\u007f", "sk-secret\u00a0"} {
		t.Run(fmt.Sprintf("%q", token), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"key": token})
			}))
			defer s.Close()
			c, _ := NewClient(s.URL, "admin")
			key, err := c.GenerateKey(context.Background(), "binding")
			if err == nil || key.Value != "" || strings.Contains(err.Error(), "sk-secret") {
				t.Fatal("malformed key accepted or disclosed")
			}
		})
	}
}

func TestStageIdenticalBytesNoRewrite(t *testing.T) {
	dir := tempRoot(t)
	data := []byte("model_list: []\n")
	if err := stage(dir, data); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "runtime/config/litellm-config.yaml")
	old := time.Unix(1000000000, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if err := stage(dir, data); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) || !after.ModTime().Equal(old) {
		t.Fatal("identical staging replaced")
	}
	if err := stage(dir, []byte("model_list: []\nfuture: true\n")); err != nil {
		t.Fatal(err)
	}
	after, _ = os.Stat(path)
	if os.SameFile(before, after) {
		t.Fatal("changed staging was not atomically replaced")
	}
}

func TestStopWithoutCredentialsOrNativeConfig(t *testing.T) {
	dir := tempRoot(t)
	write(t, filepath.Join(dir, ".env"), "COMPOSE_PROJECT_NAME=lilac-recovery\nLITELLM_PORT=invalid\n")
	write(t, filepath.Join(dir, "docker-compose.yml"), "services: {}\n")
	write(t, filepath.Join(dir, "litellm-config.yaml"), "invalid: [")
	f := &fakeRunner{}
	r := Runtime{Runner: f, HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("stop probed HTTP")
		return nil, errors.New("unexpected HTTP")
	})}}
	if _, err := r.Execute(context.Background(), dir, "stop", false); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || f.calls[1][len(f.calls[1])-1] != "down" {
		t.Fatal(f.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "runtime")); !os.IsNotExist(err) {
		t.Fatal("stop staged config")
	}
}

type deadlineRunner struct {
	t       *testing.T
	minimum time.Duration
}

func (r deadlineRunner) Run(ctx context.Context, _, _ string, _ ...string) error {
	d, ok := ctx.Deadline()
	if !ok || time.Until(d) < r.minimum {
		r.t.Error("configured timeout not propagated")
	}
	return errors.New("stop before activation")
}

func TestRuntimeConfiguredTimeout(t *testing.T) {
	dir := tempRoot(t)
	if _, err := Init(dir, InitOptions{}); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Runner: deadlineRunner{t, 9 * time.Minute}, Timeout: 10 * time.Minute}
	if _, err := r.Execute(context.Background(), dir, "start", false); err == nil {
		t.Fatal("expected runner failure")
	}
	r.Timeout = -time.Second
	if _, err := r.Execute(context.Background(), dir, "start", true); err == nil {
		t.Fatal("negative timeout accepted")
	}
}
