// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/targetio"
)

type Observation struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// Registration checks list metadata only. Never ask sbx to resolve the callback.
func (k Kit) Registration(ctx context.Context) bool {
	for _, scope := range [][]string{{"--global"}, {"--sandbox", k.Name}} {
		args := append([]string{"secret", "ls", "--service", k.Service(), "--json"}, scope...)
		out, e := run(ctx, args...)
		var list struct {
			Secrets []json.RawMessage `json:"secrets"`
		}
		want := 0
		if scope[0] == "--sandbox" {
			want = 1
		}
		if e != nil || json.Unmarshal(out, &list) != nil || list.Secrets == nil || len(list.Secrets) != want {
			return false
		}
	}
	return true
}

func (k Kit) NetworkPolicy(ctx context.Context) string {
	out, err := run(ctx, "policy", "ls", k.Name, "--type", "network", "--json")
	var data struct {
		Rules []struct {
			Status, Decision string
			Resources        []string
		}
	}
	if err == nil && json.Unmarshal(out, &data) == nil {
		for _, rule := range data.Rules {
			if rule.Status == "active" && rule.Decision == "allow" && slices.Contains(rule.Resources, k.Resource) {
				return "exact active allow rule declared; effective connectivity requires a guest probe"
			}
		}
	}
	return "no exact active allow rule established"
}

func (r Runtime) SendTestMessage(ctx context.Context, model string) error {
	row, err := Observe(ctx, r.Kit.Name)
	if err != nil || row.ID != r.ID || row.State != "running" {
		return errors.New("sandbox no longer matches running binding")
	}
	const invoke = `
import sys
kit,agent,model,origin=sys.argv[1:]
try:
    home=Path.home()
    if (home/".local/state/lilac/sbx"/kit/"ready").read_text()!=kit: sys.exit(1)
    behaves_as=None
    anthropic=False
    if agent=="opencode":
        folder=Path(os.environ.get("XDG_CONFIG_HOME") or home/".config")/"opencode"
        paths=[p for p in (folder/"opencode.json",folder/"opencode.jsonc") if p.exists()]
        if len(paths)!=1: sys.exit(1)
        provider=json.loads(paths[0].read_text())["providers"]["lilac"]
        base=origin.rstrip("/").removesuffix("/v1")+"/v1"
        if (provider["package"]!="@opencode/ai/providers/openai-compatible" or
                provider["settings"]!={"baseURL":base,"apiKey":"proxy-managed"} or model not in provider["models"]): sys.exit(1)
        package=provider["models"][model].get("package")
        anthropic=package=="@opencode/ai/providers/anthropic-compatible"
        if package is not None and not anthropic: sys.exit(1)
    else:
        settings=json.loads((home/".claude/settings.json").read_text())
        behaves_as=next((r.get("behavesAs") for r in settings.get("modelPicker",{}).get("options",[]) if r.get("model")==model),None)
        env=settings["env"]
        if (env.get("ANTHROPIC_BASE_URL")!=origin or env.get("ANTHROPIC_AUTH_TOKEN")!="proxy-managed" or
                settings.get("apiKeyHelper") or env.get("ANTHROPIC_CUSTOM_HEADERS") or env.get("ANTHROPIC_API_KEY")): sys.exit(1)
    ok=native_message(dict(behaves_as=behaves_as,anthropic=anthropic,kit=kit,client=agent,model=model,url=origin,key="proxy-managed"))
except Exception:
    ok=False
sys.exit(0 if ok else 1)
`
	_, err = run(ctx, "exec", "--no-start", r.Kit.Name, guestPython, "-IB", "-c", targetio.MessageHelper+invoke, r.Kit.ID, r.Kit.Client, model, r.Kit.Gateway)
	if err != nil {
		return errors.New("native reply not verified")
	}
	row, err = Observe(ctx, r.Kit.Name)
	if err != nil || row.ID != r.ID {
		return errors.New("sandbox identity not confirmed after native turn")
	}
	return nil
}

// Observe never uses exec: exec on a stopped sbx 0.55 sandbox starts it.
func Observe(ctx context.Context, name string) (Observation, error) {
	var row Observation
	data, err := run(ctx, "daemon", "status", "--json")
	var daemon struct {
		Status string `json:"status"`
	}
	if err != nil || json.Unmarshal(data, &daemon) != nil || daemon.Status != "running" {
		return row, errors.New("cannot establish that sbx daemon is running")
	}
	data, err = run(ctx, "inspect", name, "--json")
	if err != nil || json.Unmarshal(data, &row) != nil {
		return Observation{}, errors.New("sandbox inventory unavailable")
	}
	id, err := uuid.Parse(row.ID)
	if err != nil || id.String() != row.ID || row.Name != name {
		return Observation{}, errors.New("sandbox identity unavailable")
	}
	return row, nil
}

// Only pass an atomic, advertised no-start flag. An inventory check alone
// cannot prevent a concurrent stop between inspection and execution.
var noStartFlag = regexp.MustCompile(`(?m)^\s*--no-start(?:\s|$)`)

// Print a small diagnostic code only; never relay headers, body or traceback.
const guestCatalogue = `import json,pathlib,ssl,sys,urllib.error,urllib.request
from urllib.parse import urlsplit
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,*args): return None
try:
    marker=pathlib.Path("/home/agent/.local/state/lilac/sbx")/sys.argv[1]/"ready"
    if marker.read_text()!=sys.argv[1] or urlsplit(sys.argv[2]).scheme!="https": sys.exit(1)
    req=urllib.request.Request(sys.argv[2],headers={"Authorization":"Bearer proxy-managed"})
    with urllib.request.build_opener(NoRedirect()).open(req,timeout=10) as response:
        buf=response.read(4194305)
        if len(buf)>4194304: sys.exit(1)
        models=json.loads(buf)["data"]
        if not isinstance(models,list): sys.exit(1)
        print("listed" if models and (not sys.argv[3] or any(m["id"]==sys.argv[3] for m in models)) else "absent")
except urllib.error.HTTPError as e: print("HTTP",e.code)
except urllib.error.URLError as e:
    print("tls" if isinstance(e.reason,ssl.SSLCertVerificationError) else "unavailable")
except (OSError,ValueError,TypeError,KeyError): print("unavailable")`

func (r Runtime) guestCatalogue(ctx context.Context, model string, noStart bool) ([]byte, error) {
	args := []string{"exec"}
	if noStart {
		args = append(args, "--no-start")
	}
	args = append(args, r.Kit.Name, guestPython, "-I", "-c", guestCatalogue, r.Kit.ID, strings.TrimRight(r.Kit.Gateway, "/")+"/v1/models", model)
	return run(ctx, args...)
}

func (r Runtime) ProbeRunning(ctx context.Context, model string) (status, reason string) {
	help, err := run(ctx, "exec", "--help")
	if err != nil || !noStartFlag.Match(help) {
		return "UNKNOWN", "runtime has no verified exec --no-start capability"
	}
	out, err := r.guestCatalogue(ctx, model, true)
	row, e := Observe(ctx, r.Kit.Name)
	if e != nil {
		return "UNKNOWN", "could not recheck sandbox identity"
	}
	if row.ID != r.ID {
		return "FAIL", "sandbox replaced during probe"
	}
	if err != nil {
		return "UNKNOWN", "guest probe unavailable"
	}
	switch strings.TrimSpace(string(out)) {
	case "listed":
		if model == "" {
			return "PASS", "nonempty catalogue listed via guest proxy"
		}
		return "PASS", "model listed via guest proxy"
	case "absent":
		return "FAIL", "model absent from guest catalogue"
	case "tls":
		return "FAIL", "guest certificate verification failed"
	}
	var code int
	if _, e := fmt.Sscanf(string(out), "HTTP %d", &code); e == nil && code >= 300 && code <= 599 {
		return "FAIL", fmt.Sprintf("HTTP %d; upstream cause unknown", code)
	}
	return "UNKNOWN", "guest request or response unavailable"
}
