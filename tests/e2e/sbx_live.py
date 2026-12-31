# SPDX-License-Identifier: GPL-3.0-or-later

"""Opt-in live callback probe for an existing, disposable sbx fixture.

The operator supplies an authenticated SSH alias, exact sandbox identity, prepared
run and private native-store session. Keys stay in memory and travel on stdin.
This runner owns cleanup of that sandbox/session, but not the gateway or tunnel.
"""
import argparse
import datetime
import json
import os
from pathlib import Path
import shlex
import subprocess
import time
import urllib.error
import urllib.request


class LiveFailure(RuntimeError):
    pass


def require(value, label):
    if not value:
        raise LiveFailure(label)


class Runner:
    def __init__(self, args):
        self.a = args
        self.service = args.service or args.sandbox
        self.session_scope = args.session_scope or args.session_root + "/session"
        self.keys = []
        self.revoked = set()
        self.refs = []
        self.events = []
        self.binding_created = False
        self.registered = False
        self.owned = False
        self.master = Path(args.master_key).read_text().strip()
        self.evidence = (os.fdopen(os.open(args.evidence, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w")
                         if args.evidence else None)
        root = args.session_root
        self.prefix = ["/usr/bin/python3", root + "/credential_session.py", "run",
                       "--scope", self.session_scope, "--"]
        self.callback = self.prefix + [root + "/bin/lilac-callback-linux-amd64",
            "--dir", root + "/state", "credential", "get", "--binding",
            self.service, "--non-interactive"]

    def event(self, label, **fields):
        item = {"event": label, "utc": datetime.datetime.now(datetime.timezone.utc).isoformat(), **fields}
        self.events.append(item)
        print(json.dumps(item), flush=True)
        if self.evidence:
            self.evidence.write(json.dumps(item) + "\n")
            self.evidence.flush()

    def remote(self, argv, data=None, check=True):
        result = subprocess.run(["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15",
                                 self.a.host, shlex.join(argv)], input=data,
                                capture_output=True, timeout=120)
        if check:
            require(result.returncode == 0, "remote command failed; output withheld")
        return result

    def python(self, source, *args):
        return self.remote(["/usr/bin/python3", "-c", source, *args])

    def api(self, route, payload, key=None):
        request = urllib.request.Request(self.a.gateway.rstrip("/") + route,
            data=json.dumps(payload).encode(), headers={"Content-Type": "application/json",
                "Authorization": "Bearer " + (self.master if key is None else key)})
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                return response.status, json.load(response)
        except urllib.error.HTTPError as error:
            return error.code, None

    def inference(self, key):
        return self.api("/v1/chat/completions", {"model": "fixture",
            "messages": [{"role": "user", "content": "fixture"}], "stream": False}, key)

    def mint(self):
        status, body = self.api("/key/generate", {"models": ["fixture"],
            "key_alias": self.service + "-" + str(len(self.keys) + 1),
            "metadata": {"purpose": "lilac-sbx-live-fixture"}})
        require(status == 200 and isinstance(body.get("key"), str), "mint failed")
        key = body["key"]
        self.keys.append(key)
        status, body = self.inference(key)
        require(status == 200 and body["choices"][0]["message"]["content"] == "lilac fixture response",
                "direct fixture oracle failed")
        return key

    def seed(self, operation, index, key=None):
        name = self.service
        account = name + "-key-" + str(index)
        if operation == "put" and index not in self.refs:
            self.refs.append(index)
        return self.remote(self.prefix + [self.a.session_root + "/bin/credential-fixture-linux-amd64",
            operation, "--dir", self.a.session_root + "/state", "--binding", name,
            "--key-id", account, "--service", name, "--account", account],
            key.encode() if key else None)

    def register(self, refresh=None, no_verify=False):
        self.registered = True  # Cleanup even if registration partially fails.
        argv = ["sbx", "secret", "set", self.service, "--sandbox", self.a.sandbox,
                "--command", shlex.join(self.callback)]
        if refresh:
            argv += ["--refresh", refresh]
        if no_verify:
            argv += ["--no-verify"]
        result = self.remote(argv)
        self.event("registered", refresh=refresh or "default-55m",
                   disk_notice=b"stored on disk" in result.stdout + result.stderr)
        self.audit_source()

    def audit_source(self):
        listing = json.loads(self.remote(["sbx", "secret", "ls", "--sandbox", self.a.sandbox,
                                         "--service", self.service, "--json"]).stdout)
        records = listing["secrets"]
        require(len(records) == 1, "scoped source record missing")
        self.event("source-listing", fields=sorted(records[0]),
                   contains_callback=shlex.join(self.callback) in json.dumps(records))
        # Inspect only the documented sbx fallback store, never print its contents.
        result = self.remote(["/usr/bin/python3", "-c", '''import base64,json,pathlib,sys
d=json.load(sys.stdin)
p=pathlib.Path.home()/".config/com.docker.sandboxes"
files=[f for f in p.rglob("*") if f.is_file() and not f.is_symlink()]
contents=[f.read_bytes() for f in files]
def expand(b,depth=0):
 if depth>4: return []
 out=[b]
 try:
  obj=json.loads(b)
  def strings(v):
   if isinstance(v,str): yield v
   elif isinstance(v,dict):
    for x in v.values(): yield from strings(x)
   elif isinstance(v,list):
    for x in v: yield from strings(x)
  for s in strings(obj): out.extend(expand(s.encode(),depth+1))
 except (ValueError,UnicodeError): pass
 try: out.extend(expand(base64.b64decode(b.strip(),validate=True),depth+1))
 except ValueError: pass
 return out
contents=[part for b in contents for part in expand(b)]
assert not any(k.encode() in b for k in d["keys"] for b in contents)
source=[b for b in contents if d["command"].encode() in b]
print(json.dumps({"plaintext_key_bytes_absent": True, "command_source_matches":len(source),
 "files_checked":len(files), "source_field_seen":any(b"command" in b for b in contents),
 "fixture_field_seen":any(b"lilac" in b for b in contents),
 "age_format_seen":any(b"age-encryption.org" in b for b in contents)}))
'''], json.dumps({"keys": self.keys, "command": shlex.join(self.callback)}).encode())
        self.event("fallback-source-audit", **json.loads(result.stdout))

    def revoke(self, key):
        if key not in self.revoked:
            require(self.api("/key/delete", {"keys": [key]})[0] == 200, "gateway deletion failed")
            self.revoked.add(key)
        require(self.inference(key)[0] in (401, 403), "gateway revocation check failed")

    def probe(self, label, success):
        start = time.monotonic()
        result = self.remote(["sbx", "exec", self.a.sandbox, "python3", self.a.guest, "probe"], check=False)
        if result.returncode and success:
            diagnostic = self.remote(["sbx", "exec", self.a.sandbox, "python3", "-c", '''import importlib.util,json,pathlib,sys,urllib.error,urllib.request
p=pathlib.Path(sys.argv[1]); spec=importlib.util.spec_from_file_location("guest",p)
m=importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
try: m.probe_request(p.parent.parent,json.loads((p.parent/"request.json").read_text()))
except urllib.error.HTTPError as e:
 b=e.read(); print(json.dumps({"http_status":e.code,"sentinel_in_error":b"proxy-managed" in b}))
except Exception as e: print(json.dumps({"exception_type":type(e).__name__}))
''', self.a.guest], check=False)
            if diagnostic.returncode == 0:
                self.event("probe-diagnostic", **json.loads(diagnostic.stdout))
        require((result.returncode == 0) == success, label + " unexpected probe outcome")
        if success:
            require(b'"verified"' in result.stdout, label + " missing verified oracle")
        self.event(label, passed=True, guest_success=success, seconds=round(time.monotonic() - start, 3))

    def identity(self):
        items = json.loads(self.remote(["sbx", "ls", "--format", "json"]).stdout)
        matches = [item for item in items if item["name"] == self.a.sandbox]
        require(len(matches) == 1 and matches[0]["id"] == self.a.sandbox_id, "sandbox identity mismatch")

    def binding(self):
        if self.a.binding_precreated:
            self.python('''import json,pathlib,sys
p=pathlib.Path.home()/".config/sbx/credentials.yaml"
assert not p.is_symlink()
d=json.loads(p.read_text()); s=json.loads(pathlib.Path(sys.argv[1]).read_text()); n=sys.argv[2]
assert d["bindings"][n] == s["bindings"][n]
''', self.a.run + "/credential-binding.json", self.service)
            self.binding_created = True
            self.event("binding-adopted-for-cleanup")
            return
        # An existing JSON document is merged; unfamiliar YAML fails without edits.
        self.python('''import json, os, pathlib, sys
os.umask(0o077)
p=pathlib.Path.home()/".config/sbx/credentials.yaml"
snippet=json.loads(pathlib.Path(sys.argv[1]).read_text())
name=sys.argv[2]
assert list(snippet["bindings"]) == [name]
assert not p.is_symlink()
data=json.loads(p.read_text()) if p.exists() else {}
assert name not in data.get("bindings", {})
data.setdefault("bindings", {})[name]=snippet["bindings"][name]
p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
temp=p.with_name("credentials.lilac-pending")
with temp.open("x") as out: json.dump(data,out)
os.chmod(temp,0o600)
temp.replace(p)
''', self.a.run + "/credential-binding.json", self.service)
        self.binding_created = True
        self.event("binding-created")

    def run(self):
        self.identity()
        self.owned = True
        scoped = json.loads(self.remote(["sbx", "secret", "ls", "--sandbox", self.a.sandbox,
                                        "--service", self.service, "--json"]).stdout)
        require(not scoped["secrets"], "pre-existing scoped source must not be overwritten")
        if self.a.binding_precreated:
            self.binding()
        globals_ = self.remote(["sbx", "secret", "ls", "--global", "--service", self.service, "--json"])
        require(not json.loads(globals_.stdout)["secrets"], "global fixture fallback exists")
        require(self.inference("proxy-managed")[0] in (401, 403), "sentinel accepted directly")
        self.probe("baseline-without-injection", False)
        if not self.a.binding_precreated:
            self.binding()
        key1 = self.mint()
        self.seed("put", 1, key1)
        require(self.remote(self.callback).stdout == key1.encode(), "native callback mismatch")
        self.register("on-demand")
        try:
            self.probe("injection-key1", True)
        except LiveFailure:
            self.event("binding-not-live", action="restart-exact-sandbox")
            self.identity()
            self.remote(["sbx", "stop", self.a.sandbox])
            self.remote(["sbx", "run", "--name", self.a.sandbox, "--detach"])
            self.identity()
            self.probe("injection-key1-after-restart", True)
        self.python_guest_sentinel()
        self.register()
        self.probe("default-cache-primed", True)
        self.seed("revoke", 1)
        result = self.remote(self.callback, check=False)
        require(result.returncode != 0 and not result.stdout, "revoked callback emitted a value")
        self.probe("default-cache-survives-source-revocation", True)
        self.register("on-demand", no_verify=True)
        self.probe("on-demand-rejects-revoked-source", False)
        self.seed("delete", 1)
        self.seed("put", 1, key1)
        self.register("1s")
        self.probe("short-cache-primed", True)
        self.seed("revoke", 1)
        time.sleep(2)
        self.probe("short-cache-expired-source-revoked", False)
        self.register("on-demand", no_verify=True)
        key2 = self.mint()
        self.seed("put", 2, key2)
        self.probe("rotation-key2", True)
        self.revoke(key1)
        self.probe("rotation-after-old-key-revocation", True)
        self.revoke(key2)
        self.probe("gateway-active-key-revoked", False)
        self.audit_source()

    def python_guest_sentinel(self):
        self.remote(["sbx", "exec", self.a.sandbox, "python3", "-c",
                     'import os; assert os.environ.get("LILAC_E2E_API_KEY") == "proxy-managed"'])
        self.event("guest-environment-sentinel-only", passed=True)

    def cleanup(self, *, stop_session=True):
        failures = []
        def attempt(label, action):
            try:
                action()
                self.event(label, passed=True)
            except Exception:
                failures.append(label)
                self.event(label, passed=False)
        for key in self.keys:
            attempt("cleanup-gateway-key", lambda key=key: self.revoke(key))
        if self.registered:
            def remove_source():
                self.remote(["sbx", "secret", "rm", self.service, "--sandbox", self.a.sandbox, "--force"])
                data = json.loads(self.remote(["sbx", "secret", "ls", "--sandbox", self.a.sandbox,
                                              "--service", self.service, "--json"]).stdout)
                require(not data["secrets"], "scoped source still present")
            attempt("cleanup-scoped-secret", remove_source)
        for index in self.refs:
            attempt("cleanup-native-ref", lambda index=index: self.seed("delete", index))
        if self.refs:
            def revoked_callback():
                result = self.remote(self.callback, check=False)
                require(result.returncode != 0 and not result.stdout, "deleted callback did not fail closed")
            attempt("cleanup-callback-fails-closed", revoked_callback)
        if self.binding_created:
            attempt("cleanup-binding", lambda: self.python('''import json,pathlib,sys,os
p=pathlib.Path.home()/".config/sbx/credentials.yaml"
assert not p.is_symlink()
d=json.loads(p.read_text()); expected=json.loads(pathlib.Path(sys.argv[1]).read_text())
n=sys.argv[2]; assert d["bindings"][n] == expected["bindings"][n]
del d["bindings"][n]
if d == {"bindings": {}}: p.unlink()
else:
 t=p.with_name("credentials.lilac-pending")
 with t.open("x") as f: json.dump(d,f)
 os.chmod(t,0o600); t.replace(p)
''', self.a.run + "/credential-binding.json", self.service))
        if self.owned:
            def remove():
                self.identity()
                self.remote(["sbx", "rm", "--force", self.a.sandbox])
                items = json.loads(self.remote(["sbx", "ls", "--format", "json"]).stdout)
                require(not any(i["name"] == self.a.sandbox or i["id"] == self.a.sandbox_id for i in items),
                        "sandbox still present")
            attempt("cleanup-sandbox", remove)
            if stop_session:
                attempt("cleanup-native-session", lambda: self.remote(["/usr/bin/python3",
                    self.a.session_root + "/credential_session.py", "stop", "--scope", self.session_scope]))
        return failures


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--evidence", help="New private JSONL evidence path; parent must exist")
    parser.add_argument("--service", help="Per-incarnation credential service/binding identity; defaults to sandbox name")
    parser.add_argument("--session-scope", help="Absolute private native-session scope; defaults to SESSION_ROOT/session")
    parser.add_argument("--binding-precreated", action="store_true",
                        help="Adopt this exact fixture binding for cleanup; operator created it before sandbox creation")
    for name in ("host", "sandbox", "sandbox-id", "run", "guest", "session-root", "gateway", "master-key"):
        parser.add_argument("--" + name, required=True)
    args = parser.parse_args()
    require(args.sandbox.startswith("lilac-e2e-"), "fixture namespace required")
    require(not args.service or args.service.startswith("lilac-e2e-"), "fixture service namespace required")
    require(not args.session_scope or Path(args.session_scope).is_absolute(), "absolute session scope required")
    runner = Runner(args)
    passed = False
    try:
        runner.run()
        passed = True
    except Exception as error:
        runner.event("blocked", detail=str(error) if isinstance(error, LiveFailure) else type(error).__name__)
    finally:
        failures = runner.cleanup()
    runner.event("result", passed=passed and not failures, cleanup_failures=failures)
    return 0 if passed and not failures else 2


if __name__ == "__main__":
    raise SystemExit(main())
