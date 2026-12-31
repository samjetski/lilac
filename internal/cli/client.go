// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/samjetski/lilac/internal/app"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/config"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/samjetski/lilac/internal/targetio"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Factories are invoked only by commands that need their capabilities.
type clientDependencies struct {
	transport func(client.Target) (client.Transport, error)
	gateway   func(string, string) (app.GatewayAPI, error)
	store     func() (secrets.Store, error)
	masterKey func(string) (string, error)
	url       func(string) (string, error)
	now       func() time.Time
}

func newClients(opts *options) *cobra.Command {
	return newClientsWithDependencies(opts, clientDependencies{
		transport: client.NewTransport,
		gateway:   func(u, k string) (app.GatewayAPI, error) { return gateway.NewClient(u, k) },
		store:     secrets.Open, masterKey: gateway.MasterKey, url: gateway.URL,
	})
}

func newClientsWithDependencies(opts *options, d clientDependencies) *cobra.Command {
	c := &cobra.Command{Use: "client", Short: "Set up and inspect client bindings"}
	c.AddCommand(newClientSetup(opts, d), newClientList(opts), newClientInspect(opts, d), newClientRefresh(opts, d))
	return c
}

type clientTargetFlags struct {
	local                                 bool
	ssh, sbx, settings, python, sshConfig string
}

func (f *clientTargetFlags) flags(c *cobra.Command) {
	c.Flags().BoolVar(&f.local, "local", false, "Select this host")
	c.Flags().StringVar(&f.ssh, "ssh", "", "SSH target alias")
	c.Flags().StringVar(&f.sbx, "sbx", "", "Named local Docker sandbox")
	c.Flags().StringVar(&f.settings, "settings", "", "Primary settings path on the target")
	c.Flags().StringVar(&f.python, "target-python", "", "Target Python 3.10+ executable")
	c.Flags().StringVar(&f.sshConfig, "ssh-config", "", "SSH configuration file for this invocation")
	c.MarkFlagsMutuallyExclusive("local", "ssh", "sbx")
}

func (f clientTargetFlags) target(c *cobra.Command) (client.Target, error) {
	t := client.Target{Kind: "local", Name: "local", Settings: f.settings, Python: f.python, SSHConfig: f.sshConfig}
	for _, v := range []struct{ name, value string }{{"settings", f.settings}, {"target-python", f.python}, {"ssh-config", f.sshConfig}} {
		if c.Flags().Changed(v.name) && v.value == "" {
			return t, fmt.Errorf("--%s must not be empty", v.name)
		}
	}
	if c.Flags().Changed("local") && !f.local {
		return t, errors.New("--local must be true when selected")
	}
	if c.Flags().Changed("ssh") {
		t.Kind, t.Name = "ssh", f.ssh
		if f.ssh == "" {
			return t, errors.New("--ssh must not be empty")
		}
	}
	if c.Flags().Changed("sbx") {
		if f.sbx == "" {
			return t, errors.New("--sbx must not be empty")
		}
		t.Kind, t.Name = "sbx", f.sbx
	}
	if c.Flags().Changed("ssh-config") && t.Kind != "ssh" {
		return t, errors.New("--ssh-config requires an SSH target")
	}
	return t, nil
}

func clientDir(c *cobra.Command, o *options) (string, error) {
	p, e := configPath(o.directory, c.Flags().Changed("dir"))
	return filepath.Dir(p), e
}

func clientArgument(_ *cobra.Command, args []string) error {
	if len(args) != 1 || (args[0] != "claude" && args[0] != "opencode") {
		return errors.New("specify one client: claude or opencode")
	}
	return nil
}

func setClientPreference(r *config.Resolution, field string, value any, source string) {
	r.Values[field], r.Origins[field] = value, source
	r.Trace = append(r.Trace, config.Contribution{Field: field, Value: value, Source: source, Operation: "set"})
}

type clientSetupEnvelope struct {
	SchemaVersion int               `json:"schema_version"`
	Preferences   config.Resolution `json:"preferences"`
	Result        app.Report        `json:"result"`
	Error         string            `json:"error,omitempty"`
}

func newClientSetup(o *options, d clientDependencies) *cobra.Command {
	var f clientTargetFlags
	var gatewayURL, probeURL, model, backgroundModel string
	var resource, activate, revoke string
	var sources []string
	var dry, adopt, create, resume, install, quiet, verbose bool
	var timeout time.Duration
	c := &cobra.Command{Use: "setup <claude|opencode>", Short: "Configure Claude or OpenCode V2", Args: clientArgument}
	f.flags(c)
	c.Flags().StringVar(&resource, "policy-resource", "", "Exact host[:port] authorized for sandbox proxy injection")
	c.Flags().StringVar(&activate, "activate-kit", "", "Register and verify the prepared kit ID on its running sandbox")
	c.Flags().StringVar(&revoke, "revoke-kit", "", "Disable the callback and revoke the kit's managed gateway keys")
	c.MarkFlagsMutuallyExclusive("activate-kit", "revoke-kit")
	c.MarkFlagsOneRequired("local", "ssh", "sbx")
	c.Flags().StringVar(&gatewayURL, "gateway-url", "", "Target-visible gateway URL")
	c.Flags().StringVar(&probeURL, "probe-url", "", "Host-side gateway probe URL")
	c.Flags().StringVar(&model, "model", "", "Model to select")
	c.Flags().StringVar(&backgroundModel, "background-model", "", "Public gateway model for Claude Code Haiku/background requests")
	c.Flags().StringArrayVar(&sources, "config-source", nil, "Native configuration source (repeat; replaces configured sources)")
	c.Flags().BoolVar(&dry, "dry-run", false, "Plan without applying changes")
	c.Flags().BoolVar(&adopt, "adopt-key", false, "Adopt an existing verified token")
	c.Flags().BoolVar(&create, "create-key", false, "Create or rotate a managed key")
	c.Flags().BoolVar(&resume, "resume", false, "Reconcile an interrupted setup; never take over an active operation")
	c.Flags().BoolVar(&install, "install", false, "Install native Claude Code (stable) or OpenCode V2 on the target if missing")
	c.Flags().BoolVarP(&quiet, "quiet", "q", false, "Suppress progress and human reports (errors and JSON remain)")
	c.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show live credential-free operation details on stderr")
	c.MarkFlagsMutuallyExclusive("quiet", "verbose")
	c.MarkFlagsMutuallyExclusive("adopt-key", "create-key")
	c.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "Setup timeout (default 10m with --install, otherwise 2m; at most 30m; bounded cleanup grace)")
	c.RunE = func(c *cobra.Command, args []string) (resultErr error) {
		name := args[0]
		if c.Flags().Changed("background-model") && (name != "claude" || backgroundModel == "") {
			return errors.New("--background-model requires Claude Code and a public model ID")
		}
		if install && !c.Flags().Changed("timeout") {
			timeout = 10 * time.Minute
		}
		if timeout <= 0 || timeout > 30*time.Minute {
			return errors.New("--timeout must be positive and at most 30m")
		}
		ctx, cancel := context.WithTimeout(c.Context(), timeout)
		defer cancel()
		t, err := f.target(c)
		if err != nil {
			return err
		}
		if c.Flags().Changed("sbx") {
			if install || adopt || f.settings != "" || f.python != "" || (activate == "" && (resume || create)) {
				return errors.New("sbx prepares a native agent kit; --resume and --create-key require --activate-kit; direct installer, adoption and target overrides are unsupported")
			}
			if c.Flags().Changed("activate-kit") && activate == "" || c.Flags().Changed("revoke-kit") && revoke == "" {
				return errors.New("provide a prepared kit UUID")
			}
			if (activate != "" || revoke != "") && (dry || resource != "" || model != "" || backgroundModel != "" || len(sources) > 0) {
				return errors.New("activation and revocation use the captured kit; remove dry-run or kit-generation overrides")
			}
		} else if c.Flags().Changed("policy-resource") || c.Flags().Changed("activate-kit") || c.Flags().Changed("revoke-kit") {
			return errors.New("sandbox kit flags require --sbx")
		}
		dir, err := clientDir(c, o)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, "lilac.yaml"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot read preferences")
		}
		ct := config.Target{Kind: t.Kind}
		if t.Kind != "local" {
			ct.Name = t.Name
		}
		r, err := config.Resolve(data, ct, name)
		if err != nil {
			return errors.New("cannot resolve preferences: check target and YAML schema")
		}
		if r.Values["statusline"] == true {
			return errors.New("statusline=true is unsupported; use native config_sources instead")
		}
		for _, v := range []struct{ flag, field, value string }{{"gateway-url", "gateway_url", gatewayURL}, {"probe-url", "probe_url", probeURL}, {"target-python", "python", f.python}} {
			if c.Flags().Changed(v.flag) {
				if v.value == "" {
					return fmt.Errorf("--%s must not be empty", v.flag)
				}
				setClientPreference(&r, v.field, v.value, "--"+v.flag)
			}
		}
		if c.Flags().Changed("config-source") {
			for k := range r.Origins {
				if strings.HasPrefix(k, "config_sources.") {
					delete(r.Origins, k)
				}
			}
			r.Trace = append(r.Trace, config.Contribution{Field: "config_sources_reset", Value: true, Source: "--config-source", Operation: "reset"})
			setClientPreference(&r, "config_sources", sources, "--config-source")
			for i, s := range sources {
				r.Origins[fmt.Sprintf("config_sources.%d", i)] = "--config-source"
				if s == "" {
					return errors.New("--config-source must not be empty")
				}
			}
		}
		value := func(k string) string { s, _ := r.Values[k].(string); return s }
		if value("probe_url") == "" && activate == "" && revoke == "" {
			u, e := d.url(dir)
			if e != nil {
				return errors.New("cannot resolve gateway probe URL")
			}
			setClientPreference(&r, "probe_url", u, "gateway.URL")
		}
		var kit sandbox.Kit
		if activate != "" || revoke != "" {
			id := activate
			if revoke != "" {
				id = revoke
			}
			kit, err = sandbox.Load(dir, id)
			if err != nil {
				return err
			}
			if kit.Name != t.Name || kit.Client != name {
				return errors.New("kit does not match requested sandbox and client")
			}
			if gatewayURL != "" && gatewayURL != kit.Gateway {
				return errors.New("gateway URL differs from prepared kit")
			}
			setClientPreference(&r, "gateway_url", kit.Gateway, "prepared kit")
			if probeURL != "" && probeURL != kit.Probe {
				return errors.New("probe URL differs from prepared kit")
			}
			setClientPreference(&r, "probe_url", kit.Probe, "prepared kit")
		}
		if value("gateway_url") == "" {
			if t.Kind == "sbx" {
				return errors.New("sbx setup requires a guest-visible --gateway-url or gateway_url preference")
			}
			if t.Kind == "ssh" {
				return errors.New("SSH setup requires --gateway-url or a gateway_url selector preference")
			}
			setClientPreference(&r, "gateway_url", value("probe_url"), "local probe_url default")
		}
		for _, k := range []string{"gateway_url", "probe_url"} {
			u, e := url.Parse(value(k))
			if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("%s must be HTTP(S) without credentials, query or fragment", k)
			}
		}
		if value("python") == "" {
			setClientPreference(&r, "python", "python3", "default")
		}
		t.Python = value("python")
		service := app.Service{Dir: dir, Now: d.now}
		var progress *operationProgress
		defer func() {
			if progress != nil {
				progress.finish(resultErr, "")
			}
		}()
		if !quiet && !dry {
			output := &progressOutput{w: c.ErrOrStderr()}
			tty := false
			if f, ok := c.ErrOrStderr().(*os.File); ok {
				tty = term.IsTerminal(int(f.Fd())) && !verbose
			}
			progress = newProgress(output, tty, "Client setup")
			progress.phaseChanged("Preparing setup")
			service.Progress = progress.phaseChanged
			if verbose {
				service.Trace = func(e app.Effect) {
					line := fmt.Sprintf("Effect: %s %s", e.Status, e.Action)
					if e.Path != "" {
						line += fmt.Sprintf(" %q", e.Path)
					}
					fmt.Fprintln(output, line)
				}
			}
		}
		key, err := d.masterKey(dir)
		if err != nil {
			return errors.New("gateway master key unavailable; configure LITELLM_MASTER_KEY or gateway environment file")
		}
		gw, err := d.gateway(value("probe_url"), key)
		if err != nil {
			return errors.New("cannot initialize gateway client")
		}
		src, _ := r.Values["config_sources"].([]string)
		setup := app.SetupOptions{Client: name, Target: t, GatewayURL: value("gateway_url"), Model: model, BackgroundModel: backgroundModel, Sources: src, DryRun: dry, AdoptKey: adopt, CreateKey: create, Resume: resume, Install: install}
		foreground := false
		if !dry && !quiet && !o.json {
			out, outOK := c.OutOrStdout().(*os.File)
			errOut, errOK := c.ErrOrStderr().(*os.File)
			foreground = outOK && errOK && term.IsTerminal(int(out.Fd())) && term.IsTerminal(int(errOut.Fd()))
		}
		if t.Kind == "sbx" {
			service.Gateway = gw
			if activate == "" && revoke == "" {
				prefs := client.PlanOptions{GatewayURL: value("gateway_url"), Model: model, BackgroundModel: backgroundModel, Sources: src}
				return prepareSandbox(ctx, c, service, t.Name, name, resource, value("probe_url"), prefs, dry, quiet, o.json)
			}
			service.Store, err = d.store()
			if err != nil {
				return errors.New("sandbox native credential store unavailable")
			}
			if revoke != "" {
				if err = service.RevokeSandbox(ctx, kit); err != nil {
					return err
				}
				if o.json {
					return writeJSON(c.OutOrStdout(), map[string]string{"kit": kit.ID, "status": "revoked"})
				}
				if !quiet {
					fmt.Fprintln(c.OutOrStdout(), "Revoked sandbox grant:", kit.ID)
				}
				return nil
			}
			runtime, err := sandbox.Connect(ctx, kit)
			if err != nil {
				return err
			}
			if foreground {
				setup.ReadWithUI = secrets.SetupReader(service.Store)
			}
			result, err := service.ActivateSandbox(ctx, kit, runtime.ID, runtime, setup)
			if o.json {
				if e := writeJSON(c.OutOrStdout(), result); e != nil {
					return e
				}
			} else if !quiet && err == nil {
				fmt.Fprintf(c.OutOrStdout(), "Sandbox: %s  Status: %s  Key: %s\n", kit.Name, result.ClientStatus, result.KeyAction)
			}
			return err
		}
		tr, err := d.transport(t)
		if err != nil {
			return errors.New("invalid target transport; check target, Python and SSH configuration")
		}
		store, err := d.store()
		if err != nil {
			store = nil
		}
		service.Gateway, service.Store = gw, store
		if foreground {
			setup.ReadWithUI = secrets.SetupReader(store)
		}
		report, err := service.Setup(ctx, tr, setup)
		err = safeClientSetupError(err)
		if progress != nil {
			progress.finish(err, "")
			progress = nil
		}
		redactURLs(&r)
		if o.json {
			env := clientSetupEnvelope{SchemaVersion: 1, Preferences: r, Result: report}
			if err != nil {
				env.Error = err.Error()
			}
			if e := writeJSON(c.OutOrStdout(), env); e != nil {
				return e
			}
		} else if !quiet && report.ClientStatus != "" {
			fmt.Fprintf(c.OutOrStdout(), "Client: %s  Status: %s  Key: %s  Dry run: %t\n", name, report.ClientStatus, report.KeyAction, report.DryRun)
			if report.Installation != nil {
				label := "Claude"
				if name == "opencode" {
					label = "OpenCode"
				}
				fmt.Fprintf(c.OutOrStdout(), "%s installation: %s (%s)\n", label, report.Installation.Path, report.Installation.Status)
				if report.Installation.Version != "" {
					fmt.Fprintf(c.OutOrStdout(), "Version: %s (%s)\n", report.Installation.Version, report.Installation.VersionSource)
				}
			}
			for _, f := range report.Files {
				fmt.Fprintf(c.OutOrStdout(), "File: %s (%s; changed=%t)\n", f.Path, f.Kind, f.Changed)
				if f.ManagedPatch != nil {
					fmt.Fprintln(c.OutOrStdout(), "Proposed gateway configuration:")
					if e := writeJSON(c.OutOrStdout(), f.ManagedPatch); e != nil {
						return e
					}
				}
				if dry && f.Kind == "claude-settings" {
					fmt.Fprintln(c.OutOrStdout(), "Current settings (redacted):")
					if e := writeJSON(c.OutOrStdout(), f.Before); e != nil {
						return e
					}
					fmt.Fprintln(c.OutOrStdout(), "Proposed settings (redacted):")
					if e := writeJSON(c.OutOrStdout(), f.After); e != nil {
						return e
					}
				}
			}
			for _, e := range report.Effects {
				fmt.Fprintf(c.OutOrStdout(), "Effect: %s %s %s\n", e.Status, e.Action, e.Path)
			}
			for _, w := range report.Warnings {
				fmt.Fprintln(c.OutOrStdout(), "Warning:", w)
			}
		}
		return err
	}
	return c
}

// Service diagnostics are bounded, except registry failures which are mapped to
// public sentinels. Never forward errors from transport/store/gateway factories.
func safeClientSetupError(err error) error {
	if err == nil {
		return nil
	}
	var user *client.UserError
	if errors.As(err, &user) {
		return user
	}
	var storeError *app.StoreOperationError
	if errors.As(err, &storeError) {
		return storeError
	}
	if errors.Is(err, registry.ErrAttemptPending) {
		return errors.New("an unfinished setup is recorded; rerun with --resume after the original operation has stopped")
	}
	for _, e := range []error{registry.ErrUnavailable, registry.ErrVersion, registry.ErrMissing, registry.ErrTargetChanged, app.ErrSetupBusy, app.ErrSetupLockUnavailable, app.ErrStoreAuthorization, app.ErrInstall, app.ErrOpenCodeInstall, targetio.ErrOpenCodeV1} {
		if errors.Is(err, e) {
			return e
		}
	}
	// app.Service replaces collaborator errors with these fixed diagnostics.
	for _, s := range []string{"target observation failed", "gateway catalogue unavailable", "client planning failed; check source files, target settings and model selection", "binding gateway URL changed; explicit replacement required", "credential materialization failed", "retained key is invalid or unavailable; retry or explicitly use --create-key", "existing authentication could not be inspected", "existing token requires explicit --adopt-key or --create-key", "existing token could not be verified against gateway", "no existing token to adopt", "gateway key generation failed", "target authentication preflight failed", "target file application failed", "primary settings verification failed", "target authentication verification failed"} {
		if err.Error() == s {
			return errors.New(s)
		}
	}
	return errors.New("client setup failed; check registry and target availability")
}

func newClientList(o *options) *cobra.Command {
	return &cobra.Command{Use: "list", Short: "List recorded bindings (offline)", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		dir, err := clientDir(c, o)
		if err != nil {
			return err
		}
		records, err := (app.Service{Dir: dir}).List(c.Context())
		if err != nil {
			return errors.New("cannot read client registry")
		}
		if o.json {
			return writeJSON(c.OutOrStdout(), records)
		}
		w := tabwriter.NewWriter(c.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tClient\tTarget\tStatus\tSettings\tLastSuccess")
		for _, r := range records {
			id := r.ID
			if len(id) > 8 {
				id = id[:8]
			}
			fmt.Fprintf(w, "%s\t%s\t%s:%s\t%s\t%s\t%s\n", id, r.Client, r.Kind, r.Target, r.Status, r.SettingsPath, r.LastSuccess.Format(time.RFC3339))
		}
		return w.Flush()
	}}
}

type clientInspection struct {
	SchemaVersion  int                     `json:"schema_version"`
	Recorded       *registry.ClientRecord  `json:"recorded,omitempty"`
	Candidates     []registry.ClientRecord `json:"candidates,omitempty"`
	Observed       *clientObserved         `json:"observed,omitempty"`
	Error          string                  `json:"error,omitempty"`
	PendingCleanup []clientCleanup         `json:"pending_cleanup,omitempty"`
}
type clientCleanup struct {
	KeyID     string    `json:"key_id"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}
type clientObserved struct {
	Identity string `json:"identity"`
	Exists   bool   `json:"exists"`
	Document any    `json:"document,omitempty"`
}

func newClientInspect(o *options, d clientDependencies) *cobra.Command {
	var f clientTargetFlags
	var id string
	var live bool
	c := &cobra.Command{Use: "inspect [claude|opencode]", Short: "Inspect recorded metadata, optionally observing current settings"}
	f.flags(c)
	c.Flags().StringVar(&id, "id", "", "Full binding ID or unique prefix")
	c.Flags().BoolVar(&live, "live", false, "Observe target identity and read current primary settings")
	c.MarkFlagsOneRequired("id", "local", "ssh", "sbx")
	c.MarkFlagsMutuallyExclusive("id", "local", "ssh", "sbx")
	c.Args = func(c *cobra.Command, args []string) error {
		if c.Flags().Changed("id") {
			if len(args) > 0 || id == "" {
				return errors.New("--id requires a nonempty ID and no positional client")
			}
			if c.Flags().Changed("settings") {
				return errors.New("--settings cannot be combined with --id")
			}
			return nil
		}
		return clientArgument(c, args)
	}
	c.RunE = func(c *cobra.Command, args []string) error {
		// ID selection determines whether an invocation SSH config is applicable.
		selection := f
		if id != "" {
			selection.sshConfig = ""
		}
		var t client.Target
		var err error
		if id == "" {
			t, err = selection.target(c)
			if err != nil {
				return err
			}
		}
		dir, err := clientDir(c, o)
		if err != nil {
			return err
		}
		records, err := (app.Service{Dir: dir}).List(c.Context())
		if err != nil {
			return errors.New("cannot read client registry")
		}
		var matches []registry.ClientRecord
		for _, r := range records {
			if id != "" {
				if strings.HasPrefix(r.ID, id) {
					matches = append(matches, r)
				}
				continue
			}
			if r.Client != args[0] || r.Kind != t.Kind || r.Target != t.Name {
				continue
			}
			if f.settings != "" {
				p, e := targetio.ResolvePath(r.Home, f.settings)
				if e != nil {
					return errors.New("invalid target settings path")
				}
				if p != r.SettingsPath {
					continue
				}
			}
			matches = append(matches, r)
		}
		if len(matches) == 0 {
			return errors.New("client binding not found")
		}
		out := clientInspection{SchemaVersion: 1}
		if len(matches) > 1 {
			out.Candidates = matches
			err = errors.New("ambiguous client binding; select a full --id from candidates")
		} else {
			r := matches[0]
			out.Recorded = &r
			cleanup, e := registry.ListKeyCleanup(c.Context(), filepath.Join(dir, registry.Filename))
			if e != nil {
				return errors.New("cannot read pending key cleanup metadata")
			}
			for _, pending := range cleanup {
				if pending.Binding == r.ID {
					out.PendingCleanup = append(out.PendingCleanup, clientCleanup{pending.KeyID, pending.Reason, pending.CreatedAt})
				}
			}
			if c.Flags().Changed("ssh-config") && r.Kind != "ssh" {
				return errors.New("--ssh-config requires an SSH target")
			}
			if c.Flags().Changed("ssh-config") && f.sshConfig == "" {
				return errors.New("--ssh-config must not be empty")
			}
			if live && r.Kind == "sbx" {
				return errors.New("sandbox guest verification is available through client setup --sbx NAME --activate-kit KIT_ID")
			}
			if live {
				python := r.TargetPython
				if python == "" {
					python = "python3"
				}
				if c.Flags().Changed("target-python") {
					python = f.python
					if python == "" {
						return errors.New("--target-python must not be empty")
					}
				}
				tr, e := d.transport(client.Target{Kind: r.Kind, Name: r.Target, Python: python, Settings: r.SettingsPath, SSHConfig: f.sshConfig})
				if e != nil {
					err = errors.New("cannot initialize target transport")
				} else {
					ctx, cancel := context.WithTimeout(c.Context(), 2*time.Minute)
					defer cancel()
					obs, e := tr.Observe(ctx)
					if e != nil {
						err = errors.New("target observation failed")
					} else if r.TargetIdentity != "" && obs.Identity != r.TargetIdentity || r.User != "" && obs.User != r.User {
						err = registry.ErrTargetChanged
					} else {
						b, exists, e := tr.Read(ctx, r.SettingsPath)
						if e != nil {
							err = errors.New("cannot read current primary settings")
						} else {
							out.Observed = &clientObserved{Identity: obs.Identity, Exists: exists}
							if exists && r.Client == "opencode" {
								out.Observed.Document, err = client.OpenCodeSummary(b)
							} else if exists {
								out.Observed.Document, err = app.RedactDocument(b)
							}
						}
					}
				}
			}
		}
		if err != nil {
			out.Error = err.Error()
		}
		if o.json {
			if e := writeJSON(c.OutOrStdout(), out); e != nil {
				return e
			}
		} else {
			if out.Recorded != nil {
				r := out.Recorded
				fmt.Fprintf(c.OutOrStdout(), "Recorded binding: %s\nClient: %s\nTarget: %s:%s\nStatus: %s\nSettings: %s\nLast success: %s\n", r.ID, r.Client, r.Kind, r.Target, r.Status, r.SettingsPath, r.LastSuccess.Format(time.RFC3339))
			}
			for _, r := range out.Candidates {
				fmt.Fprintf(c.OutOrStdout(), "Candidate: %s %s:%s %s\n", r.ID, r.Kind, r.Target, r.SettingsPath)
			}
			for _, p := range out.PendingCleanup {
				fmt.Fprintf(c.OutOrStdout(), "Pending key cleanup: %s %s\n", p.KeyID, p.Reason)
			}
			if out.Observed != nil {
				fmt.Fprintf(c.OutOrStdout(), "Observed current state: identity=%s exists=%t\n", out.Observed.Identity, out.Observed.Exists)
				if out.Observed.Document != nil {
					if e := writeJSON(c.OutOrStdout(), out.Observed.Document); e != nil {
						return e
					}
				}
			}
		}
		return err
	}
	return c
}
