# SPDX-License-Identifier: GPL-3.0-or-later

"""Kill real CLI processes before forwarding generation and after upstream minting."""
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import sqlite3
import subprocess
import threading
import urllib.parse
import uuid


def require(value, message):
    if not value:
        raise RuntimeError(message)


def crash_recovery(**arguments):
    return {"recovery": "passed",
            "minted": _crash_recovery(**arguments, before_forward=False),
            "absent": _crash_recovery(**arguments, before_forward=True)}


def _crash_recovery(*, cli, env, setup, controller, binding, token_a,
                    snapshot, registry_snapshot, keycount, api, tokens, call, before_forward):
    destination = urllib.parse.urlsplit(setup[setup.index("--probe-url") + 1])
    minted, release = threading.Event(), threading.Event()
    state = {"token": None, "alias": None, "generates": 0, "forwarded": 0,
             "alias_deletes": [], "searches": [], "error": False}

    class Proxy(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def forward(self):
            connection = http.client.HTTPConnection(destination.hostname, destination.port, timeout=15)
            try:
                parsed = urllib.parse.urlsplit(self.path)
                if parsed.path not in ("/v1/models", "/model/info", "/key/generate", "/key/delete", "/key/list"):
                    self.send_error(404)
                    return
                size = int(self.headers.get("Content-Length", "0"))
                require(0 <= size <= 65536, "proxy request exceeds fixture bound")
                body = self.rfile.read(size) if size else None
                if self.path == "/key/generate":
                    state["generates"] += 1
                    require(state["generates"] == 1, "unexpected generation during recovery")
                    state["alias"] = json.loads(body)["key_alias"]
                    if before_forward:
                        minted.set()  # Intent is durable; no request has reached the gateway.
                        require(release.wait(45), "held pre-forward request exceeded deadline")
                        return  # Never forward, even after the test releases the killed caller.
                    state["forwarded"] += 1
                connection.request(self.command, self.path, body=body,
                                   headers={key: self.headers[key] for key in ("Authorization", "Content-Type")
                                            if key in self.headers})
                response = connection.getresponse()
                data = response.read(1024 * 1024)
                if self.path == "/key/generate":
                    require(response.status == 200, "unexpected mint status during recovery")
                    state["token"] = json.loads(data)["key"]
                    tokens.append(state["token"])  # Cleanup even if a later assertion fails.
                    minted.set()
                    require(release.wait(45), "held generation response exceeded deadline")
                elif self.path == "/key/delete" and body:
                    requested = json.loads(body)
                    if "key_aliases" in requested:
                        state["alias_deletes"].append((requested["key_aliases"], response.status))
                elif parsed.path == "/key/list":
                    query = urllib.parse.parse_qs(parsed.query)
                    require(self.command == "GET" and query == {
                        "search": [state["alias"]], "return_full_object": ["true"], "size": ["1"]},
                        "absence check did not search the exact alias with full objects and size 1")
                    document = json.loads(data)
                    require(isinstance(document, dict), "key-list response was not an object")
                    # Record schema/count metadata only, never key objects or aliases.
                    state["searches"].append({"http": response.status,
                        "authenticated": bool(self.headers.get("Authorization")),
                        "fields": sorted(document), "keys_type": type(document.get("keys")).__name__,
                        "keys_count": len(document["keys"]) if isinstance(document.get("keys"), list) else None,
                        "total_count_type": type(document.get("total_count")).__name__,
                        "total_count": document.get("total_count") if type(document.get("total_count")) is int else None})
                self.send_response(response.status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            except (BrokenPipeError, ConnectionResetError):
                pass  # Expected after killing the CLI that owns the held request.
            except Exception:
                state["error"] = True
            finally:
                connection.close()

        do_GET = forward
        do_POST = forward

    server = ThreadingHTTPServer(("127.0.0.1", 0), Proxy)
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    proxied = list(setup)
    proxied[proxied.index("--probe-url") + 1] = "http://127.0.0.1:" + str(server.server_port)
    process = None
    before_files, before_count = snapshot(), keycount()

    def rows(sql, parameters=()):
        connection = sqlite3.connect((controller / "state.db").as_uri() + "?mode=ro", uri=True)
        try:
            return connection.execute(sql, parameters).fetchall()
        finally:
            connection.close()

    try:
        process = subprocess.Popen([*cli, *proxied, "--create-key"], env=env,
                                   stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        require(minted.wait(12), "CLI did not reach held generation request")
        require(process.poll() is None, "CLI exited before deterministic crash")
        intent = rows("SELECT key_id,service,account,reason FROM key_cleanup WHERE binding_id=? AND resolved_at=''", (binding,))
        require(len(intent) == 1 and intent[0][3] == "inflight_generation", "generation intent not durable before response")
        key_id, service, account, _ = intent[0]
        require(state["alias"] == binding + "-" + key_id and service == "lilac.client." + binding
                and account == key_id, "durable generation alias differs from request alias")
        held_count = before_count + (0 if before_forward else 1)
        require(keycount() == held_count, "held generation key count mismatch")
        pending_state = registry_snapshot()
        busy = call([*proxied, "--resume"], failure=True)
        require(busy.returncode != 0 and b"another setup owns this state root" in busy.stdout + busy.stderr,
                "concurrent resume did not fail busy")
        require(registry_snapshot() == pending_state and snapshot() == before_files,
                "concurrent resume reset state or wrote target")
        process.kill()
        process.communicate(timeout=5)
        release.set()
        if not before_forward:
            require(api("/v1/models", state["token"])[0] == 200, "unpublished key is not live after crash")
        retry = call(proxied, failure=True)
        require(retry.returncode != 0 and b"--resume" in retry.stdout + retry.stderr,
                "ordinary retry did not require explicit resume")
        before_dry = (registry_snapshot(), snapshot(), keycount())
        dry = json.loads(call([*proxied, "--resume", "--dry-run"]).stdout)["result"]
        require(dry["dry_run"] and dry["key_action"] == "reuse", "dry resume did not plan retained key reuse")
        require((registry_snapshot(), snapshot(), keycount()) == before_dry, "dry resume changed state, target, or keys")
        resumed = json.loads(call([*proxied, "--resume"]).stdout)["result"]
        require(resumed["client_status"] == "succeeded" and resumed["key_action"] == "reuse",
                "resume did not succeed with published key A")
        require(state["generates"] == 1 and keycount() == before_count, "resume minted another key or left key B")
        deletion_status = 404 if before_forward else 200
        require(state["alias_deletes"] == [([state["alias"]], deletion_status)],
                "resume did not request deletion of the exact persisted alias")
        require(state["forwarded"] == (0 if before_forward else 1), "unexpected forwarded generation")
        if before_forward:
            require(len(state["searches"]) == 1, "absent recovery did not perform one authenticated search")
            search = state["searches"][0]
            require(search["http"] == 200 and search["authenticated"] and search["keys_type"] == "list"
                    and search["keys_count"] == 0 and search["total_count_type"] == "int" and search["total_count"] == 0,
                    "unexpected empty-search metadata: " + json.dumps(search, sort_keys=True))
        else:
            require(not state["searches"], "successful alias deletion unexpectedly required a search")
            require(api("/v1/models", state["token"])[0] in (401, 403), "unpublished key not revoked")
        require(api("/v1/models", token_a)[0] == 200, "retained key A no longer works")
        require(snapshot() == before_files and not any(f["changed"] for f in resumed["files"]),
                "resume unnecessarily rewrote target settings")
        require(not rows("SELECT key_id FROM key_cleanup WHERE binding_id=? AND resolved_at=''", (binding,)),
                "cleanup intent remains pending after resume")
        inspected = json.loads(call(["client", "inspect", "--id", binding]).stdout)
        require(not inspected.get("pending_cleanup"), "inspect reports pending cleanup after resume")
        require(not state["error"], "recovery proxy failed")
        count = keycount()
        empty = api("/key/delete", body={"key_aliases": []})[0]
        missing = api("/key/delete", body={"key_aliases": ["application-missing-" + uuid.uuid4().hex]})[0]
        require(keycount() == count and api("/v1/models", token_a)[0] == 200,
                "empty/nonexistent alias request affected retained key")
        return {"recovery": "passed", "held_mints": 0 if before_forward else 1, "resume_mints": 0,
                "key_count_before": before_count, "key_count_held": held_count,
                "key_count_recovered": before_count, "pending_cleanup": 0,
                "exact_alias_delete_http": deletion_status, "absence_search": state["searches"], "empty_aliases_http": empty,
                "nonexistent_alias_http": missing}
    finally:
        if process and process.poll() is None:
            process.kill()
            process.communicate(timeout=5)
        release.set()
        server.shutdown()
        thread.join(timeout=5)
        server.server_close()
