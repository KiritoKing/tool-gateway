"""Opt-in live test. No credentials or tool responses are printed or persisted."""
import json
import os
from pathlib import Path
import re
import signal
import secrets
import subprocess
import sys
import tempfile
import urllib.request
import urllib.error

examples = Path(__file__).resolve().parents[1] / "examples"
gateway = str(Path(sys.argv[1]).resolve())
env = dict(os.environ, GATEWAY_READER=secrets.token_hex(32), GATEWAY_OPS=secrets.token_hex(32))
env.pop("SENTRY_ACCESS_TOKEN", None)


def call(name, *args):
    p = subprocess.run(
        ["mcporter", "--config", str(config), "call", "gateway." + name, *args, "--output", "text"],
        capture_output=True, env=env, timeout=40, text=True, cwd=tmp,
    )
    if p.returncode:
        raise RuntimeError(f"{name}: mcporter failed ({p.returncode})")
    return p.stdout.strip()


with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)
    (root / "plugins").symlink_to(examples / "plugins")
    source = (examples / "gateway.yaml").read_text()
    (root / "gateway.yaml").write_text(source.replace("127.0.0.1:8787", "127.0.0.1:0"))
    server = subprocess.Popen([gateway, "serve"], cwd=tmp, env=env, stderr=subprocess.PIPE, text=True)
    try:
        for line in server.stderr:
            match = re.fullmatch(r"serving (127\.0\.0\.1:\d+)/mcp\n", line)
            if match:
                break
        else:
            raise RuntimeError("gateway did not start")
        addr = match[1]
        config = root / "mcporter.json"
        config.write_text((examples / "mcporter.json").read_text().replace("127.0.0.1:8787", addr))
        try:
            urllib.request.urlopen("http://" + addr + "/mcp", timeout=4)
            raise RuntimeError("anonymous access")
        except urllib.error.HTTPError as err:
            assert err.code == 401
        print("anonymous 401")
        reports = json.loads(call("aihot_weeklies", "limit=1"))
        assert reports["count"] == len(reports["items"]) == 1 and reports["items"][0]["week"]
        print("AIHOT weeklies OK")
        assert call("obsidian_count").isdigit()
        print("Obsidian CLI count OK")
        assert "已登录" in call("xhs_status")
        print("XHS Playwright login status OK")
        # Revoke one grant on the running service. Exercise an explicit MCP call
        # instead of inferring enforcement from discovery.
        subprocess.run(
            [gateway, "account", "revoke", "reader", "obsidian_count", "--apply"],
            cwd=tmp, env=env, check=True, capture_output=True, timeout=8,
        )
        server.send_signal(signal.SIGHUP)
        for line in server.stderr:
            if "reload rejected" in line:
                raise RuntimeError("reload failed")
            if "available tools before ACL" in line:
                break
        payload = {"jsonrpc": "2.0", "id": 9, "method": "tools/call",
                   "params": {"name": "obsidian_count", "arguments": {}}}
        req = urllib.request.Request("http://" + addr + "/mcp", data=json.dumps(payload).encode(),
                                     headers={"Authorization": "Bearer " + env["GATEWAY_READER"],
                                              "Content-Type": "application/json",
                                              "Accept": "application/json, text/event-stream"})
        with urllib.request.urlopen(req, timeout=5) as res:
            denied = json.load(res)
            assert denied["error"]["code"] == -32602
        assert len(json.loads(call("aihot_weeklies", "limit=1"))["items"]) == 1
        print("CLI revoke, reload, direct-call denial and unrelated grant OK")
    finally:
        server.terminate()
        server.wait(timeout=30)
