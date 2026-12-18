"""Exercise two gateway processes over SSH on loopback. No system SSH configuration."""
import asyncio
from contextlib import asynccontextmanager
import os
from pathlib import Path
import re
import secrets
import sys
import tempfile

import asyncssh

host = "127.0.0.1"
examples = Path(__file__).resolve().parents[1] / "examples"
binary = str(Path(sys.argv[1]).resolve())
relay = secrets.token_hex(32)
reader = secrets.token_hex(32)
base_env = {k: os.environ[k] for k in ("PATH", "HOME", "LANG", "USER", "TMPDIR") if k in os.environ}


@asynccontextmanager
async def gateway(profile, forward=None):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        (root / "plugins").mkdir()
        for file in (examples / "plugins").glob("*.yaml"):
            data = file.read_text().replace(":18788/", f":{forward or 18788}/")
            (root / "plugins" / file.name).write_text(data)
        conf = re.sub(r"^listen: .*", "listen: 127.0.0.1:0", (examples / profile).read_text())
        (root / "gateway.yaml").write_text(conf)
        env = dict(base_env, DESKTOP_RELAY=relay)
        if forward:
            env.update(GATEWAY_OPS=secrets.token_hex(32), GATEWAY_READER=reader)
        proc = await asyncio.create_subprocess_exec(
            binary, "serve", env=env, cwd=tmp, stderr=asyncio.subprocess.PIPE,
        )
        try:
            while line := await proc.stderr.readline():
                m = re.match(rb"serving 127\.0\.0\.1:(\d+)/mcp", line)
                if m:
                    yield int(m[1])
                    return
            raise RuntimeError("startup failed")
        finally:
            if proc.returncode is None:
                proc.terminate()
            await proc.wait()


async def check(port):
    with tempfile.TemporaryDirectory() as tmp:
        config = Path(tmp) / "mcporter.json"
        config.write_text((examples / config.name).read_text().replace(":8787/", f":{port}/"))
        for tool in ["obsidian_count", "xhs_status"]:
            p = await asyncio.create_subprocess_exec(
                "mcporter", "--config", str(config), "call", "gateway." + tool, "--output", "text",
                cwd=tmp, env=dict(base_env, GATEWAY_READER=reader),
                stderr=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE,
            )
            stdout, _ = await p.communicate()
            valid = stdout.strip().isdigit() if tool == "obsidian_count" else "已登录" in stdout.decode()
            if p.returncode or not valid:
                raise RuntimeError(f"{tool} failed")
            print(f"{tool} OK over SSH")


async def main():
    host_key = asyncssh.generate_private_key("ssh-ed25519")
    client_key = asyncssh.generate_private_key("ssh-ed25519")

    class ForwardOnly(asyncssh.SSHServer):
        def public_key_auth_supported(self):
            return True

        def validate_public_key(self, username, key):
            return username == "demo" and key == client_key.convert_to_public()

        def connection_requested(self, dest_host, dest_port, orig_host, orig_port):
            return (dest_host, dest_port) == (host, desktop)

    async with gateway("desktop.yaml") as desktop:
        async with asyncssh.listen(host, 0, server_factory=ForwardOnly, server_host_keys=[host_key]) as ssh:
            async with asyncssh.connect(
                host, ssh.get_port(), username="demo", config=None, agent_path=None,
                known_hosts=([host_key.convert_to_public()], [], []), client_keys=[client_key],
            ) as conn:
                async with conn.forward_local_port(host, 0, host, desktop) as tunnel:
                    async with gateway("lxc.yaml", tunnel.get_port()) as central:
                        await check(central)


asyncio.run(asyncio.wait_for(main(), 90))
