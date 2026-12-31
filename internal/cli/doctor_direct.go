// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/config"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/samjetski/lilac/internal/targetio"
)

func targetPrefs(data []byte, row registry.ClientRecord) (config.Resolution, error) {
	target := config.Target{Kind: row.Kind}
	if row.Kind != "local" {
		target.Name = row.Target
	}
	return config.Resolve(data, target, row.Client)
}

func doctorPreferences(ctx context.Context, r *doctorReport, data []byte, row registry.ClientRecord) error {
	p, err := targetPrefs(data, row)
	if err != nil {
		return errors.New("invalid client preferences")
	}
	roots, _ := p.Values["config_sources"].([]string)
	if err := client.ValidateSources(ctx, row.Client, roots); err != nil {
		return errors.New("native source tree is missing, unsafe, invalid or has conflicting destinations")
	}
	if p.Values["statusline"] == true {
		return errors.New("statusline preference unsupported; use native configuration sources")
	}
	selection := "no matching selectors"
	if len(p.Selectors) > 0 {
		selection = "selectors " + strings.Join(p.Selectors, " → ")
	}
	r.add("preferences for "+row.Client, "CONFIG", fmt.Sprintf("%s; %d native source directories", selection, len(roots)))
	for _, field := range []string{"python", "gateway_url", "probe_url", "config_sources"} {
		if origin := p.Origins[field]; origin != "" {
			r.add(field, "CONFIG", "from "+origin)
		}
	}
	return nil
}

func (r *doctorReport) unboundSandbox(ctx context.Context, dir string, row registry.ClientRecord, send bool) func() bool {
	r.add("binding", "INFO", "no activated binding recorded")
	ids, _ := filepath.Glob(filepath.Join(dir, "kits", "*", "manifest.json"))
	for _, p := range ids {
		if k, e := sandbox.Load(dir, filepath.Base(filepath.Dir(p))); e == nil && k.Name == row.Target && k.Client == row.Client {
			r.add("kit", "INFO", "prepared "+k.ID+"; creation and activation not verified")
		}
	}
	return func() bool {
		obs, err := sandbox.Observe(ctx, row.Target)
		if err != nil {
			r.add("sbx inventory", "UNKNOWN", err.Error())
		} else {
			r.add("sbx inventory", "INFO", obs.ID+" ("+obs.State+")")
		}
		r.add("guest /v1/models", "NOT RUN", "no activated binding")
		r.add("native inference", "NOT RUN", "no activated binding")
		return err == nil && !send
	}
}

func (r *doctorReport) retained(ctx context.Context, dir string, row registry.ClientRecord, credentials bool) ([]byte, bool) {
	db := filepath.Join(dir, registry.Filename)
	a, err := registry.ReadActive(ctx, db, row.ID)
	if err != nil {
		r.add("binding credential", "FAIL", "no readable active reference (missing, revoked or invalid)")
		return nil, false
	}
	owned, err := registry.IsKeyManaged(ctx, db, row.ID, a.KeyID)
	if err != nil {
		r.add("credential ownership", "UNKNOWN", "cannot read registry")
		return nil, false
	}
	kind := "adopted"
	if owned {
		kind = "managed"
	}
	r.add("credential ownership", "INFO", kind)
	store, err := secrets.Open()
	var value []byte
	reason := "retained key readable without prompting"
	if err == nil {
		value, err = store.Get(ctx, a.Ref)
		if credentials && errors.Is(err, secrets.ErrLocked) && ctx.Err() == nil {
			if read := secrets.SetupReader(store); read != nil {
				clear(value)
				value, err = doctorForegroundRead(ctx, a.Ref, read)
				reason = "retained key readable with foreground authorization"
			}
		}
	}
	if err != nil {
		clear(value)
		reason := secrets.SafeStoreError(err).Error()
		if runtime.GOOS == "darwin" && errors.Is(err, secrets.ErrLocked) {
			reason += "; unlock the keychain or run lilac credential authorize --binding " + row.ID + " from a local desktop terminal"
		}
		r.add("native credential store", "FAIL", reason)
		return nil, false
	}
	r.add("native credential store", "PASS", reason)
	return value, true
}

// A native Keychain dialog may outlive the command deadline.
func doctorForegroundRead(ctx context.Context, ref secrets.Ref, read func(context.Context, secrets.Ref) ([]byte, error)) ([]byte, error) {
	type result struct {
		value []byte
		err   error
	}
	done := make(chan result)
	go func() {
		value, err := read(ctx, ref)
		select {
		case done <- result{value, err}:
		case <-ctx.Done():
			clear(value)
		}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *doctorReport) direct(ctx context.Context, dir string, data []byte, row registry.ClientRecord, sshConfig, probeOverride, pythonOverride string, send, credentials bool) (func() bool, bool, error) {
	p, err := targetPrefs(data, row)
	if err != nil {
		return nil, false, errors.New("invalid preferences")
	}
	python, _ := p.Values["python"].(string)
	if row.TargetPython != "" {
		python = row.TargetPython
	}
	if pythonOverride != "" {
		python = pythonOverride
	}
	tr, err := targetio.NewTransport(targetio.Target{Kind: row.Kind, Name: row.Target, Python: python, Settings: row.SettingsPath, SSHConfig: sshConfig})
	if err != nil {
		return nil, false, err
	}
	probe, _ := p.Values["probe_url"].(string)
	if probeOverride != "" {
		probe = probeOverride
	}
	if probe == "" {
		probe, err = gateway.URL(dir)
	}
	for _, endpoint := range []struct{ source, raw string }{{"host probe URL", probe}, {"bound target URL", row.GatewayURL}} {
		if u, e := url.Parse(endpoint.raw); e == nil && u.User == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") {
			r.add(endpoint.source, "CONFIG", u.Scheme+"://"+u.Host)
		}
	}
	key, e := gateway.MasterKey(dir)
	var cat gateway.Catalogue
	if err == nil && e == nil {
		var gw *gateway.Client
		gw, err = gateway.NewClient(probe, key)
		if err == nil {
			cat, err = gw.DiagnosticCatalogue(ctx)
		}
	} else {
		err = errors.New("cannot initialize gateway probe")
	}
	hostOK := err == nil
	if hostOK {
		r.add("host /v1/models", "PASS", fmt.Sprintf("%d models listed", len(cat.Models)))
	} else {
		r.add("host /v1/models", "UNKNOWN", "gateway catalogue unavailable")
	}
	var retained []byte
	var readable bool
	if row.ID != "" {
		r.add("registry.status", "INFO", row.Status)
		if !row.LastVerified.IsZero() {
			r.add("registry.last_verified", "HISTORY", row.LastVerified.UTC().Format(time.RFC3339Nano)+" identity "+row.TargetIdentity)
		}
		if row.Status == "succeeded" {
			retained, readable = r.retained(ctx, dir, row, credentials)
		}
	} else {
		r.add("binding", "INFO", "no binding recorded; checking target prerequisites only")
	}
	return func() bool {
		defer clear(retained)
		obs, e := tr.Observe(ctx)
		if e != nil {
			r.add("target helper", "UNKNOWN", "target or Python 3.10+ unavailable")
			return false
		}
		if row.ID != "" && (row.TargetIdentity == "" || row.TargetIdentity != obs.Identity || row.User != obs.User || row.Home != obs.Home) {
			r.add("target identity", "FAIL", "recorded identity, user or home does not match")
			return false
		}
		r.add("target helper", "PASS", obs.Platform+"; Python "+obs.PythonVersion)
		installation, e := tr.(targetio.Installer).EnsureClient(ctx, row.Client, true)
		installed := e == nil && installation.Status == "present"
		if installed {
			reason := "executable present"
			if installation.Version != "" {
				reason += "; " + installation.Version + " (" + installation.VersionSource + ")"
			}
			if row.Client == "opencode" && strings.HasPrefix(installation.Version, "1.") {
				installed = false
				r.add("client installation", "FAIL", "OpenCode V1; V2 required")
			} else {
				r.add("client installation", "PASS", reason)
			}
		} else {
			r.add("client installation", "FAIL", "client missing or prerequisites unavailable; see client setup --install")
		}
		if row.ID == "" {
			r.add("native inference", "NOT RUN", "no bound route")
			return installed && !send && !credentials
		}
		if row.Status != "succeeded" {
			r.add("target credential", "NOT RUN", "binding has no current successful setup; inspect client history")
			return false
		}
		doc, exists, e := tr.Read(ctx, row.SettingsPath)
		if e != nil || !exists {
			r.add("native settings", "FAIL", "primary settings missing or unreadable")
			return false
		}
		defer clear(doc)
		if row.Client == "opencode" && (filepath.Base(row.SettingsPath) == "opencode.json" || filepath.Base(row.SettingsPath) == "opencode.jsonc") {
			other := strings.TrimSuffix(row.SettingsPath, "c")
			if other == row.SettingsPath {
				other += "c"
			}
			otherDoc, present, err := tr.Read(ctx, other)
			clear(otherDoc)
			if present || err != nil {
				r.add("native settings", "FAIL", "cannot establish a unique OpenCode JSON/JSONC configuration")
				return false
			}
		}
		selected, token, options, e := client.MessageRoute(doc, row.Client, row.SettingsPath, row.GatewayURL, r.Model)
		if e != nil {
			r.add("native settings", "FAIL", e.Error())
			return false
		}
		if r.Model == "" {
			r.ModelSource = "native settings"
		} else {
			r.ModelSource = "--model"
		}
		r.Model = selected
		if row.Client == "opencode" {
			raw, exists, e := tr.Read(ctx, row.SettingsPath+".lilac-key")
			if e != nil || !exists {
				r.add("target credential", "FAIL", "missing or unsafe Lilac key file")
				return false
			}
			token = string(raw)
			clear(raw)
		}
		modelOK := hostOK && r.checkModels(cat)
		if token == "" {
			r.add("target credential", "FAIL", "no credential in the configured native slot")
			return false
		}
		matched := readable && bytes.Equal([]byte(token), retained)
		switch {
		case !readable:
			r.add("target credential", "NOT RUN", "cannot compare: retained credential unavailable")
		case !matched:
			r.add("target credential", "FAIL", "delivered credential does not match readable retained key")
		default:
			r.add("native settings", "PASS", "bound route and credential match")
		}
		if !matched && !credentials {
			r.add("target /v1/models", "NOT RUN", "target credential comparison not established")
			return false
		}
		if err := tr.(targetio.ModelVerifier).VerifyModel(ctx, obs, row.GatewayURL, token, selected); err != nil {
			reason := "target catalogue unavailable"
			for _, code := range []string{"target_changed", "model_not_listed", "invalid_catalogue", "catalogue_rejected", "catalogue_tls_failed"} {
				if err.Error() == "target helper: "+code {
					reason = code
					break
				}
			}
			r.add("target /v1/models", "FAIL", reason)
			return false
		}
		r.add("target /v1/models", "PASS", "target authenticated; bound catalogue checked")
		ready := installed && modelOK && matched
		return r.message(send, ready, func() error {
			return tr.(targetio.MessageSender).SendTestMessage(ctx, obs, row.Client, selected, row.GatewayURL, token, options)
		}) && ready
	}, hostOK, nil
}
