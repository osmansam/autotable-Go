"""Build the exact committed pre-feature website in isolated scratch space."""
import concurrent.futures
import copy
import http.server
import io
import json
import os
from pathlib import Path
import socket
import secrets
import subprocess
import tarfile
import tempfile
import threading
import time
import urllib.request

root = Path(__file__).resolve().parents[1]
website = Path(os.environ.get("DOMAIN_WEBSITE_ROOT", str(root.parent / "ozmishow-nextjs"))).resolve()
artifact = Path(tempfile.mkdtemp(prefix="autotable-domain-legacy-baseline-"))
print(f"Legacy baseline artifacts: {artifact}", flush=True)
base = "97685f34c07d7f585ea643ae9bbb80ee92ee61d9"
source = artifact / "source"
source.mkdir()
archive = subprocess.check_output(["git", "archive", base], cwd=website)
with tarfile.open(fileobj=io.BytesIO(archive)) as tree:
    tree.extractall(source, filter="data")
(source / "node_modules").symlink_to(website / "node_modules", target_is_directory=True)
workflow_path = artifact / "workflow.json"
subprocess.run(["node", "--import", "tsx", "-e", "const {workflowResponse}=require('./tests/fixtures/public-page-workflow.ts');require('node:fs').writeFileSync(process.argv[1],JSON.stringify(workflowResponse()));", str(workflow_path)], cwd=website, check=True)
workflow = json.loads(workflow_path.read_text())
counts = {"domains": 0, "metadata": 0, "workflow": 0}
lock = threading.Lock()
class API(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_): pass
    def send(self, body):
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def do_GET(self):
        if "/dynamic/page" in self.path:
            import urllib.parse
            page = int(urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query).get("page", ["1"])[0])
            rows = [{"id": str(i), "hostname": f"customer{i}.example.test", "projectKey": f"project{i}", "status": "active", "type": "custom"} for i in range((page-1)*100, min(page*100, 200))]
            with lock: counts["domains"] += 1
            self.send({"data": {"items": rows, "totalItems": 200}})
        else:
            with lock: counts["metadata"] += 1
            self.send({"data": {"sourceLocale": "en", "defaultLocale": "en", "enabledLocales": ["en"]}})
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", "0")))
        body = copy.deepcopy(workflow)
        body["data"]["config"]["projectKey"] = self.path.split("/")[4]
        with lock: counts["workflow"] += 1
        self.send(body)
api = http.server.ThreadingHTTPServer(("127.0.0.1", 0), API)
threading.Thread(target=api.serve_forever, daemon=True).start()
env = os.environ.copy()
for key in list(env):
    if key.startswith(("AUTOTABLE_DOMAIN_", "PROJECT_DOMAINS_")):
        del env[key]
env.update(ADMIN_SESSION_SECRET=secrets.token_hex(32), PROJECT_DOMAINS_NATIVE="false", NEXT_PUBLIC_BACKEND_URL=f"http://127.0.0.1:{api.server_port}/api/v1/fixture", NEXT_PUBLIC_PROJECT_BASE_DOMAIN="platform.example.test")
server = None
try:
    with open(artifact / "build.log", "w") as log:
        subprocess.run(["node", "node_modules/next/dist/bin/next", "build"], cwd=source, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
    probe = socket.socket(); probe.bind(("127.0.0.1", 0)); port = probe.getsockname()[1]; probe.close()
    server = subprocess.Popen(["node", "node_modules/next/dist/bin/next", "start", "--hostname", "127.0.0.1", "--port", str(port)], cwd=source, env=env, stdout=open(artifact / "server.log", "w"), stderr=subprocess.STDOUT)
    for _ in range(100):
        if server.poll() is not None: raise RuntimeError("baseline server exited")
        try:
            if urllib.request.urlopen(f"http://127.0.0.1:{port}/autotable-logo-512.png", timeout=1).status == 200: break
        except OSError: pass
        time.sleep(.1)
    def read(i):
        start = time.perf_counter()
        try:
            response = urllib.request.urlopen(urllib.request.Request(f"http://127.0.0.1:{port}/collection", headers={"Host": f"customer{i%200}.example.test"}), timeout=10)
            response.read()
            return {"ms": (time.perf_counter()-start)*1000, "status": response.status}
        except Exception:
            return {"ms": (time.perf_counter()-start)*1000, "status": 0}
    cold = [read(i) for i in range(200)]
    warm = []
    start = time.monotonic()
    with concurrent.futures.ThreadPoolExecutor(max_workers=100) as pool:
        pending = []
        for i in range(3000):
            pause = start+i/50-time.monotonic()
            if pause > 0: time.sleep(pause)
            pending.append(pool.submit(read, i))
        warm = [task.result() for task in pending]
    def summary(rows):
        values = sorted(row["ms"] for row in rows)
        return {"requests": len(rows), "errors": sum(row["status"] != 200 for row in rows), "p50": values[int(len(values)*.5)-1], "p95": values[int(len(values)*.95)-1], "p99": values[int(len(values)*.99)-1]}
    result = {"base": base, "baseline": "exact committed pre-feature code; unrelated initial dirty edits excluded", "versions": {"next": "15.5.12", "node": subprocess.check_output(["node", "--version"], text=True).strip()}, "projects": 200, "warmRate": 50, "warmSeconds": 60, "cold": summary(cold), "warm": summary(warm), "backendReads": counts, "nativeLookups": 0}
    (artifact / "benchmark.json").write_text(json.dumps(result, indent=2))
    print(json.dumps(result), flush=True)
    assert result["cold"]["errors"] == result["warm"]["errors"] == 0
finally:
    if server is not None and server.poll() is None:
        server.terminate()
        try: server.wait(timeout=10)
        except subprocess.TimeoutExpired: server.kill(); server.wait(timeout=5)
    api.shutdown()
