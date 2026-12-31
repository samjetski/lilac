// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// Never copy tool stderr, full Docker inspection data or raw config into reports.
func toolOutput(ctx context.Context, dir, name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	var output diagnosticOutput
	cmd.Stdout = &output
	if cmd.Run() != nil {
		return "", false
	}
	return output.buf.String(), true
}

type diagnosticOutput struct{ buf bytes.Buffer }

func (b *diagnosticOutput) Write(p []byte) (int, error) {
	if len(p) > 65536-b.buf.Len() {
		return 0, errors.New("diagnostic output limit exceeded")
	}
	return b.buf.Write(p)
}

var doctorVersion = regexp.MustCompile(`\b[0-9]+\.[0-9]+(?:\.[0-9]+)?\b`)
var dockerLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func systemDoctor(ctx context.Context, c *cobra.Command, o *options, dir string) error {
	r := doctorReport{Target: "system", ObservedAt: time.Now().UTC()}
	r.add("controller", "INFO", fmt.Sprintf("lilac %s; %s/%s", o.version, runtime.GOOS, runtime.GOARCH))
	source := "user default"
	if c.Flags().Changed("dir") {
		source = "--dir"
	} else if os.Getenv("LILAC_HOME") != "" {
		source = "LILAC_HOME"
	}
	r.add("configuration root", "CONFIG", dir+" ("+source+")")
	info, err := os.Lstat(dir)
	switch {
	case os.IsNotExist(err):
		r.add("bootstrap", "FAIL", "root absent; run lilac init")
	case err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0:
		r.add("bootstrap", "FAIL", "root must be a real directory not writable by group or others")
	default:
		r.add("bootstrap", "PASS", "root present")
	}
	prefs, err := gateway.ReadConfigFile(filepath.Join(dir, "lilac.yaml"))
	if err != nil && !os.IsNotExist(err) {
		r.add("preferences", "FAIL", "unsafe or unreadable lilac.yaml")
	} else {
		for _, agent := range []string{"claude", "opencode"} {
			if err := doctorPreferences(ctx, &r, prefs, registry.ClientRecord{Kind: "local", Client: agent}); err != nil {
				r.add("preferences for "+agent, "FAIL", err.Error())
			}
		}
	}
	var aliases []string
	composeOK := false
	for _, file := range []string{"docker-compose.yml", "litellm-config.yaml"} {
		data, e := gateway.ReadConfigFile(filepath.Join(dir, file))
		if e != nil || gateway.ValidateNative(data) != nil {
			r.add(file, "FAIL", "missing, unsafe or invalid native YAML; check bootstrap files")
			continue
		}
		if file == "docker-compose.yml" {
			composeOK = true
			r.add(file, "PASS", "native YAML readable")
			continue
		}
		var config struct {
			Models []struct {
				Name string `yaml:"model_name"`
			} `yaml:"model_list"`
		}
		if yaml.Unmarshal(data, &config) != nil {
			r.add(file, "FAIL", "cannot read native model_list")
		} else {
			r.add(file, "PASS", fmt.Sprintf("%d configured route entries", len(config.Models)))
			for _, m := range config.Models {
				aliases = append(aliases, m.Name)
			}
		}
		staged, e := gateway.ReadConfigFile(filepath.Join(dir, "runtime/config", file))
		switch {
		case os.IsNotExist(e):
			r.add("staged YAML", "INFO", "not staged; start or apply the gateway")
		case e != nil:
			r.add("staged YAML", "FAIL", "unsafe or unreadable staged file")
		case !bytes.Equal(staged, data):
			r.add("staged YAML", "FAIL", "differs from root source; review before gateway reload")
		default:
			r.add("staged YAML", "PASS", "matches root source")
		}
	}
	project, identity, err := gateway.InspectEnvironment(dir)
	if err != nil {
		r.add(".env", "FAIL", "missing, unsafe or invalid environment/project identity")
	} else {
		r.add("Compose project", "CONFIG", project)
		if !identity {
			r.add("root identity", "UNKNOWN", "no LILAC_ROOT_ID; verify volume ownership before adoption")
		}
		if st, e := os.Lstat(filepath.Join(dir, ".env")); e == nil && st.Mode().Perm()&0077 != 0 {
			r.add(".env permissions", "FAIL", "environment file readable by other users")
		}
	}
	rows, err := registry.ListClients(ctx, filepath.Join(dir, registry.Filename))
	if err != nil {
		r.add("registry", "FAIL", "unreadable or incompatible registry")
	} else {
		r.add("registry", "INFO", fmt.Sprintf("%d recorded bindings", len(rows)))
	}
	if len(rows) > 0 {
		counts := map[string]int{}
		for _, row := range rows {
			counts[row.Status]++
		}
		for _, state := range []string{"pending", "failed", "revoked", "succeeded"} {
			if counts[state] > 0 {
				r.add("binding lifecycle", "INFO", fmt.Sprintf("%d %s", counts[state], state))
			}
		}
		pending, err := registry.ListKeyCleanup(ctx, filepath.Join(dir, registry.Filename))
		if err != nil {
			r.add("credential cleanup", "UNKNOWN", "cannot read cleanup metadata")
		} else if len(pending) > 0 {
			r.add("credential cleanup", "FAIL", fmt.Sprintf("%d pending; inspect affected bindings", len(pending)))
		}
	}
	backend := "unsupported platform"
	switch runtime.GOOS {
	case "darwin":
		backend = "macOS Keychain"
	case "linux":
		backend = "Linux Secret Service"
	}
	r.add("credential backend", "INFO", backend+"; no individual key requested")
	base, urlErr := gateway.URL(dir)
	key, keyErr := gateway.MasterKey(dir)
	if urlErr != nil {
		r.add("gateway port", "FAIL", "cannot resolve LITELLM_PORT")
	} else {
		reason := base
		if os.Getenv("LITELLM_PORT") != "" {
			reason += " (LITELLM_PORT environment override)"
		}
		r.add("host probe URL", "CONFIG", reason)
	}
	if keyErr != nil {
		r.add("gateway master key", "FAIL", "not available from environment or .env")
	} else {
		r.add("gateway master key", "INFO", "available; acceptance checked by authenticated catalogue request")
	}
	inspectDocker(ctx, &r, dir, project, composeOK)
	if urlErr == nil && keyErr == nil {
		inspectGateway(ctx, &r, dir, base, key, aliases)
	} else {
		r.add("gateway HTTP probes", "NOT RUN", "host URL or master key unavailable")
	}
	r.add("native inference", "NOT RUN", "system diagnosis does not select a client")
	if o.json {
		if err := writeJSON(c.OutOrStdout(), r); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(c.OutOrStdout(), "System; %s\n", r.ObservedAt.Format(time.RFC3339))
		printDoctorChecks(c.OutOrStdout(), r.Checks)
	}
	for _, v := range r.Checks {
		if v.Status == "FAIL" || v.Status == "UNKNOWN" && v.Source != "root identity" {
			return errors.New("system diagnostics did not all pass")
		}
	}
	return nil
}

func inspectDocker(ctx context.Context, r *doctorReport, dir, project string, composeOK bool) {
	// Tool discovery does not start Docker or change the user's context.
	if _, err := exec.LookPath("docker"); err != nil {
		r.add("Docker", "FAIL", "Docker CLI not on PATH")
	} else {
		for _, v := range []struct {
			name string
			args []string
		}{{"Docker CLI", []string{"--version"}}, {"Docker Compose", []string{"compose", "version", "--short"}}, {"Docker Engine", []string{"version", "--format", "{{.Server.Version}}"}}} {
			raw, ok := toolOutput(ctx, "", "docker", v.args...)
			version := doctorVersion.FindString(raw)
			if !ok || version == "" {
				r.add(v.name, "FAIL", "version unavailable; check installation and Docker context")
			} else {
				r.add(v.name, "PASS", version)
			}
		}
		if raw, ok := toolOutput(ctx, "", "docker", "context", "show"); ok && dockerLabel.MatchString(strings.TrimSpace(raw)) {
			r.add("Docker context", "INFO", strings.TrimSpace(raw))
		}
		if composeOK && project != "" {
			prefix := []string{"compose", "--project-name", project, "--env-file", ".env", "-f", "docker-compose.yml"}
			expected, validated := toolOutput(ctx, dir, "docker", append(prefix, "config", "--services")...)
			if !validated || strings.TrimSpace(expected) == "" {
				r.add("effective Compose config", "FAIL", "Compose cannot validate the project")
			} else {
				r.add("effective Compose config", "PASS", "project validated")
				text, ok := toolOutput(ctx, dir, "docker", append(prefix, "ps", "--all", "--format", `{{.Service}} {{.State}} {{.Health}}`)...)
				if !ok {
					r.add("Compose services", "UNKNOWN", "inventory unavailable")
				} else if strings.TrimSpace(text) == "" {
					r.add("Compose services", "FAIL", "configured project has no containers; see gateway start")
				} else {
					observed := map[string]bool{}
					for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
						fields := strings.Fields(line)
						if len(fields) < 2 || len(fields) > 3 {
							r.add("Compose services", "UNKNOWN", "unrecognized service state")
							continue
						}
						valid := true
						for _, v := range fields {
							valid = valid && dockerLabel.MatchString(v)
						}
						if !valid {
							r.add("Compose services", "UNKNOWN", "invalid inventory fields")
							continue
						}
						status := "PASS"
						if fields[1] != "running" || len(fields) == 3 && fields[2] != "healthy" {
							status = "FAIL"
						}
						r.add("Compose service "+fields[0], status, strings.Join(fields[1:], " "))
						observed[fields[0]] = true
					}
					for _, service := range strings.Fields(expected) {
						if dockerLabel.MatchString(service) && !observed[service] {
							r.add("Compose service "+service, "FAIL", "configured service has no container")
						}
					}
				}
			}
		}
	}
}

func inspectGateway(ctx context.Context, r *doctorReport, dir, base, key string, aliases []string) {
	ready, e := (gateway.Runtime{}).Execute(ctx, dir, "status", false)
	if e != nil || !ready.Ready {
		r.add("/health/readiness", "FAIL", "gateway not ready at configured host URL")
	} else {
		r.add("/health/readiness", "PASS", "host readiness endpoint succeeded")
	}
	gw, _ := gateway.NewClient(base, key)
	cat, e := gw.DiagnosticCatalogue(ctx)
	if e != nil {
		r.add("host /v1/models", "FAIL", e.Error())
	} else {
		r.add("host /v1/models", "PASS", fmt.Sprintf("administrator catalogue lists %d public groups", len(cat.Models)))
		listed := map[string]bool{}
		for _, m := range cat.Models {
			listed[m.ID] = true
		}
		for _, alias := range aliases {
			if alias != "" && !strings.Contains(alias, "*") && !listed[alias] {
				r.add("configured routes", "FAIL", "a configured alias is absent from the administrator catalogue")
				break
			}
		}
		if len(cat.Models) == 0 {
			r.add("model routes", "INFO", "empty catalogue; configure a route before client setup")
		}
		for _, w := range cat.Warnings {
			r.add("host /model/info", "INFO", w)
		}
	}
}
