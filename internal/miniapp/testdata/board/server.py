"""Loopback-only synthetic HTTP server for Mini App Board browser checks."""

import json
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

ROOT = Path(__file__).resolve().parents[2]
FIXTURES = Path(__file__).resolve().parent
FIXTURE_SESSION = "fixture-" + "session"


def benchmark_state(server):
    statuses = ["working", "blocked", "idle", "done", "error", "unknown", ""]
    runtimes = ["pi", "Claude Code", "Codex"]
    agents = []
    for index in range(server.benchmark_sessions):
        rex_state = statuses[index % len(statuses)]
        if index == 0 and server.benchmark_moved:
            rex_state = "blocked"
        conv = 20000 + index + (50000 if index == 0 and server.benchmark_replaced else 0)
        agent = {
            "title": f"Synthetic benchmark task {index + 1}",
            "name": f"Benchmark agent {index + 1}",
            "pane": f"benchmark-pane-{index + 1}",
            "agent": runtimes[index % len(runtimes)],
            "folder": f"/tmp/rex-tg-board-benchmark/project-{index % 8}",
            "state": "waiting" if rex_state == "blocked" else rex_state,
            "rexState": rex_state,
            "topic": {
                "thread": 10000 + index,
                "conv": conv,
                "name": f"Benchmark topic {index + 1}",
            },
        }
        if rex_state == "done":
            agent["doneAt"] = "2026-12-09T10:00:00Z"
            agent["doneSeen"] = False
        agents.append(agent)
    return {
        "at": f"benchmark-{server.control_reads:04d}",
        "paused": False,
        "agents": agents,
        "topics": [],
        "automations": [],
        "starters": [],
        "folders": [],
        "can_send_prompts": True,
    }


class FixtureServer(ThreadingHTTPServer):
    def __init__(self, address):
        super().__init__(address, Handler)
        self.phase = "initial"
        self.status_changed = False
        self.fail_refresh = False
        self.launch_requests = []
        self.peek_requests = []
        self.prompt_requests = []
        self.seen_actions = []
        self.done_seen = False
        self.slow_next_prompt = False
        self.local_redeems = []
        self.local_session_reads = []
        self.benchmark_sessions = 0
        self.benchmark_moved = False
        self.benchmark_replaced = False
        self.automation_history = False
        self.control_reads = 0
        self.open_wait = 0.0
        self.open_fail = 0
        self.open_as = ""
        self.version = ""


class Handler(BaseHTTPRequestHandler):
    server: FixtureServer

    def log_message(self, _format, *_args):
        return

    def send_bytes(self, body, content_type, status=200, headers=None):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        if headers:
            for name, value in headers.items():
                self.send_header(name, value)
        self.end_headers()
        self.wfile.write(body)

    def send_json(self, payload, status=200, headers=None):
        if getattr(self, "part", None) is not None:
            self.part.append((status, payload))
            return
        # rex-tg never lets a browser keep data; a Back navigation would show it.
        self.send_bytes(json.dumps(payload).encode(), "application/json; charset=utf-8", status, {"Cache-Control": "no-store", **({"X-Rex-App": self.server.version} if self.server.version else {}), **(headers or {})})

    def ask_part(self, path):
        self.path, self.part = path, []
        self.do_GET()
        answer, self.part = self.part[0], None
        return answer

    def open_page(self, query):
        """What /api/open of rex-tg does: the page and its first data in one answer."""
        page_id = query.get("id", [""])[0]
        if not page_id:
            status, launch = self.ask_part("/api/launch?" + urlsplit(self.path).query)
            if status != 200 or "page" not in launch:
                return (launch, status) if status != 200 else ({"launch": launch}, 200)
            page_id = self.server.open_as or launch["page"]
        status, page = self.ask_part("/api/page?id=" + page_id)
        if status != 200:
            return page, status
        first = {"control": "api/control?id=%s", "annotate": "api/annotate?id=%s"}.get(page["kind"])
        out = {"id": page_id, "page": page}
        if first:
            status, data = self.ask_part("/" + first % page_id)
            if status == 200:
                out.update(path=first % page_id, data=data)
        return out, 200

    def do_GET(self):
        request = urlsplit(self.path)
        query = parse_qs(request.query)
        path = request.path
        if path == "/test/state/move":
            self.server.phase = "moved"
            self.send_json({"phase": self.server.phase})
            return
        if path == "/test/state/status":
            self.server.status_changed = True
            self.send_json({"changed": True})
            return
        if path == "/test/state/reset-run":
            self.server.phase = "initial"
            self.server.status_changed = False
            self.server.fail_refresh = False
            self.server.done_seen = False
            self.server.slow_next_prompt = False
            self.server.benchmark_sessions = 0
            self.server.benchmark_moved = False
            self.server.benchmark_replaced = False
            self.server.automation_history = False
            self.server.control_reads = 0
            self.server.launch_requests = []
            self.server.peek_requests = []
            self.server.prompt_requests = []
            self.server.seen_actions = []
            self.server.local_redeems = []
            self.server.local_session_reads = []
            self.send_json({"reset": True})
            return
        if path == "/test/state/reset-board":
            self.server.phase = "initial"
            self.server.status_changed = False
            self.server.fail_refresh = False
            self.server.done_seen = False
            self.server.slow_next_prompt = False
            self.server.benchmark_sessions = 0
            self.server.benchmark_moved = False
            self.server.benchmark_replaced = False
            self.server.automation_history = False
            self.send_json({"reset": True})
            return
        if path == "/test/state/benchmark":
            try:
                count = int(query.get("n", ["0"])[0])
            except ValueError:
                count = 0
            if count not in (10, 50, 200):
                self.send_json({"error": "Choose 10, 50 or 200 sessions."}, 400)
                return
            self.server.phase = "initial"
            self.server.status_changed = False
            self.server.fail_refresh = False
            self.server.done_seen = False
            self.server.slow_next_prompt = False
            self.server.benchmark_sessions = count
            self.server.automation_history = False
            self.server.benchmark_moved = False
            self.server.benchmark_replaced = False
            self.server.control_reads = 0
            self.server.launch_requests = []
            self.server.prompt_requests = []
            self.server.seen_actions = []
            self.send_json({"sessions": count})
            return
        if path == "/test/state/automation-history":
            self.server.automation_history = True
            self.send_json({"enabled": True})
            return
        if path == "/test/state/benchmark-move":
            self.server.benchmark_moved = True
            self.send_json({"moved": True})
            return
        if path == "/test/state/benchmark-replace":
            self.server.benchmark_replaced = True
            self.send_json({"replaced": True})
            return
        if path == "/test/control-reads":
            self.send_json({"count": self.server.control_reads})
            return
        if path == "/test/state/refresh":
            self.server.fail_refresh = query.get("fail") == ["1"]
            self.send_json({"fail": self.server.fail_refresh})
            return
        if path == "/test/telegram.js":
            self.send_bytes(b"window.Telegram = {WebApp: {initData: '', ready() {}, expand() {}, openLink(url) { window.fixtureOpenedLink = url; }}};", "text/javascript")
            return
        if path == "/test/requests":
            self.send_json(self.server.launch_requests)
            return
        if path == "/test/peek-requests":
            self.send_json(self.server.peek_requests)
            return
        if path == "/test/prompts":
            self.send_json(self.server.prompt_requests)
            return
        if path == "/test/seen-actions":
            self.send_json(self.server.seen_actions)
            return
        if path == "/test/slow-next-prompt":
            self.server.slow_next_prompt = True
            self.send_json({"slow": True})
            return
        if path == "/test/local-redeems":
            self.send_json(self.server.local_redeems)
            return
        if path == "/test/local-session-reads":
            self.send_json(self.server.local_session_reads)
            return
        if path == "/test/smoke":
            body = (FIXTURES / "smoke.html").read_bytes()
            self.send_bytes(body, "text/html; charset=utf-8", headers={"Cache-Control": "no-store"})
            return
        if path == "/test/benchmark":
            body = (FIXTURES / "benchmark.html").read_bytes()
            self.send_bytes(body, "text/html; charset=utf-8", headers={"Cache-Control": "no-store"})
            return
        if path == "/app":
            body = (ROOT / "app.html").read_bytes()
            telegram_script = b'<script src="https://telegram.org/js/telegram-web-app.js"></script>'
            local = query.get("local") == ["1"]
            mock = b'<script src="/test/telegram.js"></script>' if query.get("mock_tg") == ["1"] else b""
            body = body.replace(telegram_script, b"" if local else mock).replace(b"/app.js\"", b"/app.js?v=0000\"")
            script_source = "'self'" if local else "'self' https://telegram.org"
            csp = "default-src 'none'; script-src " + script_source + "; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; media-src 'self'; base-uri 'none'; form-action 'none'"
            self.send_bytes(body, "text/html; charset=utf-8", headers={"Content-Security-Policy": csp, "Cache-Control": "no-store"})
            return
        if path == "/app.js":
            self.send_bytes((ROOT / "app.js").read_bytes(), "text/javascript; charset=utf-8", headers={"Cache-Control": "no-store"})
            return
        if path == "/ui-sdk-0.1.0-beta.24.js":
            self.send_bytes((ROOT / "third_party/ui-sdk-0.1.0-beta.24.js.gz").read_bytes(), "text/javascript; charset=utf-8", headers={"Content-Encoding": "gzip", "Cache-Control": "public, max-age=604800, immutable"})
            return
        if path == "/ui-sdk-0.1.0-beta.24.css":
            self.send_bytes((ROOT / "third_party/ui-sdk-0.1.0-beta.24.css").read_bytes(), "text/css; charset=utf-8", headers={"Cache-Control": "public, max-age=604800, immutable"})
            return
        if path == "/test/state/open":
            self.server.open_wait = float(query.get("wait", ["0"])[0])
            self.server.open_fail = int(query.get("fail", ["0"])[0])
            self.server.open_as = query.get("as", [""])[0]
            self.server.version = query.get("version", [""])[0]
            self.send_json({"ok": True})
            return
        if path == "/api/open":
            time.sleep(self.server.open_wait)
            if self.server.open_fail:
                self.send_json({"error": "Synthetic refusal."}, self.server.open_fail)
                return
            self.send_json(*self.open_page(query))
            return
        if path == "/api/page":
            page_id = query.get("id", [""])[0]
            if page_id == "fixture-control":
                self.send_json({"kind": "control", "title": "Synthetic Panel"})
            elif page_id == "fixture-files":
                self.send_json({"kind": "files", "title": "Synthetic files"})
            elif page_id == "fixture-changes":
                self.send_json({"kind": "changes", "title": "Synthetic changes"})
            elif page_id.startswith("fixture-annotate-"):
                conv = page_id.rsplit("-", 1)[-1]
                self.send_json({"kind": "annotate", "title": "Synthetic Annotate " + conv, "thread": 9100, "conv": int(conv), "can_send_notes": True})
            else:
                self.send_json({"error": "Synthetic page not found."}, 404)
            return
        if path == "/api/files":
            page_id = query.get("id", [""])[0]
            file_path = query.get("path", [""])[0]
            if page_id != "fixture-files":
                self.send_json({"error": "Synthetic file page not found."}, 404)
            elif file_path == "":
                self.send_json({"entries": [
                    {"name": "src", "dir": True},
                    {"name": "README.md", "dir": False, "size": 64},
                ]})
            elif file_path == "src":
                self.send_json({"entries": [
                    {"name": "empty", "dir": True},
                    {"name": "main.go", "dir": False, "size": 128},
                    {"name": "nested", "dir": True},
                ]})
            elif file_path == "src/nested":
                self.send_json({"entries": [
                    {"name": "deeper", "dir": True},
                    {"name": "nested.md", "dir": False, "size": 48},
                ]})
            elif file_path == "src/nested/deeper":
                self.send_json({"entries": [
                    {"name": "deep.txt", "dir": False, "size": 16},
                ]})
            elif file_path == "src/empty":
                self.send_json({"entries": []})
            elif file_path == "README.md":
                self.send_json({"html": "<p>Synthetic README contents.</p>"})
            elif file_path == "src/main.go":
                self.send_json({"html": "<p>Synthetic main.go contents.</p>"})
            else:
                self.send_json({"error": "Synthetic file not found."}, 404)
            return
        if path == "/api/changes":
            page_id = query.get("id", [""])[0]
            file_path = query.get("path", [""])[0]
            if page_id != "fixture-changes":
                self.send_json({"error": "Synthetic changes page not found."}, 404)
            elif file_path == "src/main.go":
                self.send_json({"html": '<div class="fdiff"><p>Synthetic diff for src/main.go</p></div>'})
            elif file_path:
                self.send_json({"error": "Synthetic change not found."}, 404)
            else:
                self.send_json({
                    "base": "head",
                    "branch": "synthetic",
                    "main": "main",
                    "turn_at": "10:00",
                    "at": "10:05",
                    "total": 3,
                    "added": 4,
                    "removed": 3,
                    "files": [
                        {"path": "README.md", "status": "added", "added": 4, "removed": 0},
                        {"path": "src/main.go", "status": "modified", "added": 2, "removed": 1},
                        {"path": "src/old.go", "status": "deleted", "added": 0, "removed": 2},
                    ],
                })
            return
        if path == "/api/control/peek":
            request_binding = {
                "thread": query.get("thread", [""])[0],
                "pane": query.get("pane", [""])[0],
                "conv": query.get("conv", [""])[0],
            }
            self.server.peek_requests.append(request_binding)
            if request_binding == {"thread": "9101", "pane": "", "conv": "501"}:
                messages = [
                    {
                        "role": "user" if index % 2 == 0 else "assistant",
                        "text": ("Synthetic preview message %d. " % index) * 10,
                    }
                    for index in range(12)
                ]
                self.send_json({"messages": messages})
            else:
                self.send_json({"error": "Synthetic session binding mismatch."}, 409)
            return
        if path == "/api/control":
            self.server.control_reads += 1
            if self.headers.get("Cookie"):
                self.server.local_session_reads.append(self.headers["Cookie"])
            if self.server.fail_refresh:
                self.send_json({"error": "Synthetic refresh failure."}, 503)
                return
            if self.server.benchmark_sessions:
                state = benchmark_state(self.server)
            else:
                filename = "control-state-moved.json" if self.server.phase == "moved" else "control-state.json"
                state = json.loads((FIXTURES / filename).read_bytes())
                if self.server.status_changed:
                    state["at"] = "10:10:10"
                    state["agents"][0]["rexState"] = "done"
                state["agents"][4]["doneSeen"] = self.server.done_seen
                for index, agent in enumerate(state["agents"]):
                    agent.update({
                        "pane": 7301 + index,
                        "label": "Synthetic pane label that is intentionally long enough to test truncation without hiding the runtime or pane number",
                        "session": "Synthetic Rex session " + str(index // 6 + 1),
                        "tab": "Synthetic Rex tab " + str(index + 1),
                        "rexId": "session:" + str(index // 6 + 1),
                        "tabId": "window:" + str(index // 2 + 1),
                        "tabPos": index % 6 // 2 + 1,
                        "tabName": "" if index // 2 == 1 else "Synthetic Rex tab " + str(index // 2 + 1),
                        "block": "rex-block-synthetic-" + str(index + 1).zfill(3),
                    })
                state["sessions"] = [
                    {"id": "session:1", "name": "Synthetic Rex session 1"},
                    {"id": "session:2", "name": "Synthetic Rex session 2", "default": True},
                ]
                state["agents"][0]["title"] = "Synthetic API cache plan with a full title that stays available when the agent card expands"
                state["agents"][10].update({"label": "Synthetic unlinked agent", "ready": True})
                state["agents"][10]["conv"] = 511
                state["topics"] = [
                    {
                        "thread": 9101, "conv": 501, "runtime": "pi", "name": "Synthetic topic with a long title for expansion",
                        "status": "live", "link": "https://t.me/fixturebot/9101", "custom": False,
                        "agent": "pi", "folder": "/tmp/rex-tg-board-fixture/api", "pane": 7301,
                        "session": "Synthetic Rex session 1", "tab": "Synthetic Rex tab 1",
                        "pane_label": state["agents"][0]["label"], "pane_block": "rex-block-synthetic-001", "since": "3m",
                    },
                    {
                        "thread": 9111, "conv": 511, "runtime": "Codex", "name": "Synthetic topic without active pane",
                        "status": "offline", "link": "https://t.me/fixturebot/9111", "custom": True,
                        "agent": "Codex", "folder": "/tmp/rex-tg-board-fixture/offline", "pane": 0,
                        "pane_block": "hidden-raw-pane-id", "since": "3h",
                    },
                ]
            if self.server.automation_history:
                # This scenario tests validation with no available origin.
                state["topics"] = []
                automation_id = "fixture-automation-history"
                state["automations"] = [{
                    "definition": {
                        "id": automation_id,
                        "revision": 1,
                        "thread": 9101,
                        "origin": 501,
                        "runtime": "pi",
                        "name": "Synthetic run history",
                        "action": "reminder",
                        "text": "Synthetic reminder; this fixture has no delivery side effects.",
                        "trigger": {"kind": "once", "at": "2026-12-13T10:00:00Z"},
                        "expires": "2026-12-14T10:00:00Z",
                        "state": "active",
                        "next": "2026-12-13T10:00:00Z",
                    },
                    "lastRun": {
                        "id": "fixture-run-complete",
                        "automation": automation_id,
                        "revision": 1,
                        "occurrence": "2026-12-11",
                        "origin": 501,
                        "state": "succeeded",
                        "started": "2026-12-11T09:00:00Z",
                        "result": "Synthetic reminder posted to its exact topic.",
                    },
                    "unknownRun": {
                        "id": "fixture-run-unknown",
                        "automation": automation_id,
                        "revision": 1,
                        "occurrence": "2026-12-12",
                        "origin": 501,
                        "state": "unknown",
                        "started": "2026-12-12T09:00:00Z",
                    },
                }]
            if state["agents"]:
                linked = state["agents"][0]
                linked["conv"] = linked["topic"]["conv"]
                linked["ready"] = True
                linked["block"] = "rex-block-synthetic-001"
            state["can_send_prompts"] = True
            self.send_json(state)
            return
        if path == "/api/launch":
            thread = query.get("t", [""])[0]
            conv = query.get("conv", [""])[0]
            self.server.launch_requests.append({"go": query.get("go", [""])[0], "thread": thread, "conv": conv})
            if thread == "9107" and conv == "507":
                self.server.phase = "moved"
                self.send_json({"error": "The linked session changed."}, 409)
                return
            known = {"501": "9101", "502": "9102", "503": "9103", "504": "9104", "505": "9105", "506": "9106", "508": "9108", "509": "9109", "510": "9110", "607": "9107"}
            if query.get("go", [""])[0] == "annotate" and thread == "9105" and not conv:
                self.send_json({"page": "fixture-annotate-505"})
            elif query.get("go", [""])[0] == "annotate" and known.get(conv) == thread:
                self.send_json({"page": "fixture-annotate-" + conv})
            else:
                self.send_json({"error": "Synthetic session binding mismatch."}, 400)
            return
        if path == "/api/annotate":
            page_id = query.get("id", [""])[0]
            conv = page_id.rsplit("-", 1)[-1]
            self.send_json({
                "title": "Synthetic history for session " + conv,
                "bot": "fixturebot",
                "items": [{"id": 1, "at": "Jan 2 10:00", "html": "<p>Synthetic answer for session " + conv + "</p><ol><li>Synthetic point one</li><li>Synthetic point two</li><li>Synthetic point three</li></ol>", "bookmarkable": False, "bookmarked": False}],
                "more": False
            })
            return
        self.send_json({"error": "Synthetic route not found."}, 404)

    def do_POST(self):
        request = urlsplit(self.path)
        query = parse_qs(request.query)
        if request.path == "/api/local/redeem":
            size = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(size))
            self.server.local_redeems.append(payload.get("ticket", ""))
            self.send_json({"ok": True}, headers={"Set-Cookie": "rex-tg-local=" + FIXTURE_SESSION + "; Path=/; HttpOnly; SameSite=Strict"})
            return
        if request.path == "/api/control/do":
            size = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(size))
            self.server.seen_actions.append(payload)
            if payload.get("op") == "board_seen" and payload.get("thread") == 9105 and payload.get("conv") == 505 and payload.get("done_at") == "2026-05-20T10:10:00Z":
                self.server.done_seen = True
                self.send_json({"ok": True, "message": "Marked as opened."})
            else:
                self.send_json({"ok": False, "message": "Synthetic Done binding mismatch."}, 409)
            return
        if request.path == "/api/annotate/send":
            size = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(size))
            self.server.prompt_requests.append({
                "page": query.get("id", [""])[0],
                "act": payload.get("act", ""),
                "text": payload.get("text", ""),
            })
            if self.server.slow_next_prompt:
                self.server.slow_next_prompt = False
                time.sleep(0.5)
            self.send_json({"ok": True, "message": "Prompt queued."})
            return
        self.send_json({"error": "Synthetic route not found."}, 404)


if __name__ == "__main__":
    server = FixtureServer(("127.0.0.1", 8765))
    print("Board fixture smoke at http://127.0.0.1:8765/test/smoke", flush=True)
    server.serve_forever()
