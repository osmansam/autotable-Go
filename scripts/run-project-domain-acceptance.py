"""Own every fixture process and database; use no production configuration."""
import json
import os
from pathlib import Path
import secrets
import signal
import urllib.error
import socket
import subprocess
import tempfile
import time
import urllib.request

root = Path(__file__).resolve().parents[1]
website = Path(os.environ.get("DOMAIN_WEBSITE_ROOT", str(root.parent / "ozmishow-nextjs"))).resolve()
assert (website / "scripts/verify-native-domain-routing.ts").is_file()
assert os.environ["AUTOTABLE_COLLABORATION_MONGO_URI"].startswith("mongodb://127.0.0.1:")
artifact = Path(tempfile.mkdtemp(prefix="autotable-domain-acceptance-"))
os.chmod(artifact, 0o700)
print(f"Acceptance artifacts: {artifact}", flush=True)
secret, context_secret = secrets.token_hex(32), secrets.token_hex(32)
(artifact / "secrets.json").write_text(json.dumps({"secret": secret, "contextSecret": context_secret}))
os.chmod(artifact / "secrets.json", 0o600)
env = os.environ.copy()
env.update(DOMAIN_ACCEPTANCE_DIR=str(artifact), DOMAIN_FIXTURE_SECRET=secret,
           DOMAIN_FIXTURE_READY=str(artifact / "fixture.json"), DOMAIN_FIXTURE_WORKFLOW=str(artifact / "workflow.json"))
subprocess.run(["node", "--import", "tsx", "-e", "const {workflowResponse}=require('./tests/fixtures/public-page-workflow.ts');require('node:fs').writeFileSync(process.env.DOMAIN_FIXTURE_WORKFLOW,JSON.stringify(workflowResponse()));"], cwd=website, env=env, check=True)
subprocess.run(["go", "build", "-tags=integration", "-o", str(artifact / "fixture"), "./cmd/domain-runtime-fixture"], cwd=root, check=True)
processes = []

def wait_until(predicate, process, seconds=30):
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        if process.poll() is not None:
            raise RuntimeError("owned fixture process exited; inspect artifacts")
        try:
            if predicate():
                return
        except (OSError, ValueError):
            pass
        time.sleep(0.2)
    raise RuntimeError("fixture startup timed out")

try:
    fixture = subprocess.Popen([str(artifact / "fixture")], cwd=root, env=env, stdout=open(artifact / "fixture.log", "w"), stderr=subprocess.STDOUT)
    processes.append(fixture)
    wait_until(lambda: (artifact / "fixture.json").is_file(), fixture)
    info = json.loads((artifact / "fixture.json").read_text())
    wait_until(lambda: urllib.request.urlopen(urllib.request.Request(info["apiOrigin"] + "/__fixture/info", headers={"Authorization": "Bearer " + secret}), timeout=1).status == 200, fixture)
    env.update(ADMIN_SESSION_SECRET=secrets.token_hex(32), PROJECT_DOMAINS_NATIVE="true", AUTOTABLE_DOMAIN_TENANT_ID=info["tenantId"],
               AUTOTABLE_DOMAIN_TARGET_ID="fixture", AUTOTABLE_DOMAIN_RUNTIME_TOKEN=secret,
               AUTOTABLE_DOMAIN_CONTEXT_SECRET=context_secret,
               NEXT_PUBLIC_BACKEND_URL=info["apiOrigin"] + "/api/v1/fixture",
               NEXT_PUBLIC_PROJECT_BASE_DOMAIN="platform.example.test", TENANT_PANEL_ORIGIN="https://panel.example.test")
    with open(artifact / "native-build.log", "w") as log:
        subprocess.run(["npm", "run", "build"], cwd=website, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
    probe = socket.socket()
    probe.bind(("127.0.0.1", 0))
    port = probe.getsockname()[1]
    probe.close()
    runtime = "http://127.0.0.1:" + str(port)
    (artifact / "runtime.json").write_text(json.dumps({"runtimeOrigin": runtime}))
    server = subprocess.Popen(["node", "node_modules/next/dist/bin/next", "start", "--hostname", "127.0.0.1", "--port", str(port)], cwd=website, env=env, stdout=open(artifact / "native-start.log", "w"), stderr=subprocess.STDOUT)
    processes.append(server)
    wait_until(lambda: urllib.request.urlopen(runtime + "/visual-builder/fonts/inter-05cf802c73c1.woff2", timeout=1).status == 200, server)
    with open(artifact / "acceptance.log", "w") as log:
        subprocess.run(["node", "--import", "tsx", "scripts/verify-native-domain-routing.ts"], cwd=website, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
    print("Production acceptance PASS", flush=True)
    # The launcher has proved this exact process owns the task data directory.
    # Pause only that child to test a real DB outage, always resuming in finally.
    mongo_pid = int(env["DOMAIN_FIXTURE_MONGO_PID"])
    os.kill(mongo_pid, signal.SIGSTOP)
    outage_start = time.monotonic()
    try:
        try:
            urllib.request.urlopen(urllib.request.Request(runtime + "/collection", headers={"Host": "customer0.example.test"}), timeout=3)
            raise AssertionError("Mongo outage served an authorized page")
        except urllib.error.HTTPError as error:
            assert error.code == 503
            assert "no-store" in error.headers.get("Cache-Control", "")
        outage_ms = (time.monotonic() - outage_start) * 1000
        assert outage_ms < 1600
        assert urllib.request.urlopen(runtime + "/visual-builder/fonts/inter-05cf802c73c1.woff2", timeout=1).status == 200
    finally:
        os.kill(mongo_pid, signal.SIGCONT)
    (artifact / "mongo-outage.json").write_text(json.dumps({"status": 503, "noStore": True, "durationMs": outage_ms, "assetStatus": 200}))
    wait_until(lambda: urllib.request.urlopen(urllib.request.Request(runtime + "/collection", headers={"Host": "customer0.example.test"}), timeout=2).status == 200, server)
    print("Real Mongo outage fails closed; asset control PASS", flush=True)
    with open(artifact / "load.log", "w") as log:
        result = subprocess.run(["bash", "loadtest/scripts/06_project_domains.sh"], cwd=root, env=env, stdout=log, stderr=subprocess.STDOUT)
    print(f"Load exit {result.returncode}; 2 means latency RELEASE BLOCKER (artifact retained)", flush=True)
    raise SystemExit(result.returncode)
finally:
    for process in reversed(processes):
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)
