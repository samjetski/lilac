// SPDX-License-Identifier: GPL-3.0-or-later

// Package sandbox prepares and activates sandbox-scoped, proxy-managed credentials.
package sandbox

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/targetio"
	"github.com/tailscale/hujson"
)

//go:embed guest.py
var guest string

//go:embed payload.dockerfile
var dockerfile string

//go:embed spec.yaml.tmpl
var specSource string

var descriptor = template.Must(template.New("spec.yaml").Parse(specSource))

const guestPython = "/opt/lilac/python/bin/python3"

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
var resourcePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*(:[0-9]+)?$`)

type Kit struct {
	ID       string   `json:"id"`
	Name     string   `json:"sandbox"`
	Client   string   `json:"client"`
	Resource string   `json:"policy_resource"`
	Gateway  string   `json:"gateway_url"`
	Probe    string   `json:"probe_url"`
	Model    string   `json:"selected_model"`
	Files    []string `json:"files"`
}

func (k Kit) Service() string        { return "lilac-" + k.ID }
func (k Kit) Path(dir string) string { return filepath.Join(dir, "kits", k.ID) }

type overlay struct {
	Path           string `json:"path"`
	Kind           string `json:"kind"`
	Content        string `json:"content"`
	DefaultedModel bool   `json:"defaulted_model,omitempty"`
}

func (k Kit) PreviewRefresh(dir, alias string, cat gateway.Catalogue) ([]client.MetadataChange, error) {
	data, err := gateway.ReadConfigFile(filepath.Join(k.Path(dir), "kit", "payload", k.ID, "overlay.json"))
	var entries []overlay
	if err != nil || json.Unmarshal(data, &entries) != nil {
		return nil, errors.New("prepared kit overlay unavailable")
	}
	for _, entry := range entries {
		if entry.Kind == k.Client+"-settings" {
			return client.PreviewKitModel([]byte(entry.Content), k.Client, k.Gateway, alias, cat.Models)
		}
	}
	return nil, errors.New("prepared kit has no client settings")
}

func Prepare(ctx context.Context, dir, name, agent, resource, probe string, opts client.PlanOptions, dry bool) (Kit, error) {
	k := Kit{ID: uuid.NewString(), Name: name, Client: agent, Resource: resource, Gateway: opts.GatewayURL, Probe: probe}
	u, err := url.Parse(opts.GatewayURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !resourcePattern.MatchString(u.Host) || strings.TrimSuffix(u.Path, "/") != "" {
		return k, errors.New("sandbox gateway must be an HTTPS origin; sbx does not inject host credentials into HTTP requests")
	}
	if resource == "" {
		resource = u.Host
		k.Resource = resource
	}
	if !namePattern.MatchString(name) || !resourcePattern.MatchString(resource) {
		return k, errors.New("specify a lowercase sandbox name and one exact --policy-resource hostname[:port]")
	}
	if _, port, ok := strings.Cut(resource, ":"); ok {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return k, errors.New("invalid policy port")
		}
	}
	if !strings.EqualFold(resource, u.Host) {
		return k, errors.New("policy resource must match the HTTPS gateway hostname and port")
	}
	p, err := client.PlanSandbox(ctx, agent, opts)
	if err != nil {
		return k, err
	}
	k.Model = p.SelectedModel
	var overlays []overlay
	for _, f := range p.Files {
		base := filepath.Base(f.Path)
		if base == ".credentials.json" || base == "auth.json" || strings.HasSuffix(base, ".lilac-key") {
			return k, errors.New("sandbox sources cannot include client credential files")
		}
		body := f.After
		if f.Kind != "text" {
			body, err = hujson.Standardize(body)
			if err != nil {
				return k, errors.New("invalid sandbox JSON overlay")
			}
		}
		rel := strings.TrimPrefix(f.Path, "/home/agent/")
		k.Files = append(k.Files, rel)
		overlays = append(overlays, overlay{rel, f.Kind, string(body), p.DefaultedModel && f.Kind == agent+"-settings"})
	}
	if dry {
		return k, nil
	}
	parent := filepath.Join(dir, "kits")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return k, err
	}
	if err = checkDirectory(dir); err != nil {
		return k, err
	}
	if err = os.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return k, err
	}
	if err = checkDirectory(parent); err != nil {
		return k, err
	}
	temp, err := os.MkdirTemp(parent, ".prepare-")
	if err != nil {
		return k, err
	}
	defer os.RemoveAll(temp)
	payload := filepath.Join(temp, "kit", "payload", k.ID)
	if err = os.MkdirAll(payload, 0700); err != nil {
		return k, err
	}
	var spec bytes.Buffer
	if err = descriptor.Execute(&spec, k); err != nil {
		return k, err
	}
	if err = os.WriteFile(filepath.Join(temp, "kit", "spec.yaml"), spec.Bytes(), 0600); err != nil {
		return k, err
	}
	if err = os.WriteFile(filepath.Join(temp, "kit", "payload.dockerfile"), []byte(dockerfile), 0600); err != nil {
		return k, err
	}
	for path, value := range map[string]any{filepath.Join(temp, "manifest.json"): k,
		filepath.Join(temp, "credential-binding.json"): map[string]any{"bindings": map[string]any{k.Service(): map[string]any{"apiKey": map[string]any{"domains": []string{resource}}}}}, filepath.Join(payload, "overlay.json"): overlays} {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return k, err
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			return k, err
		}
	}
	for name, body := range map[string]string{"guest.py": guest, "helper.py": targetio.Helper} {
		if err = os.WriteFile(filepath.Join(payload, name), []byte(body), 0600); err != nil {
			return k, err
		}
	}
	return k, os.Rename(temp, k.Path(dir))
}

func Load(dir, id string) (Kit, error) {
	var k Kit
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id {
		return k, errors.New("invalid kit ID")
	}
	for _, p := range []string{dir, filepath.Join(dir, "kits"), filepath.Join(dir, "kits", id)} {
		if err := checkDirectory(p); err != nil {
			return k, err
		}
	}
	path := filepath.Join(dir, "kits", id, "manifest.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return k, errors.New("expected a private regular kit manifest")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return k, errors.New("cannot read prepared kit")
	}
	if json.Unmarshal(data, &k) != nil || k.ID != id || !namePattern.MatchString(k.Name) || (k.Client != "opencode" && k.Client != "claude") {
		return Kit{}, errors.New("invalid prepared kit manifest")
	}
	return k, nil
}

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("kit state requires a real directory not writable by group or others")
	}
	return nil
}
