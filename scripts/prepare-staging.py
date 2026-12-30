#!/usr/bin/env python3
"""Prepare an isolated staging bundle. Never read .env or contact a service."""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
from urllib.parse import urlparse

ROOT = Path(__file__).resolve().parents[1]

def prepare(destination: Path, hostname: str, panel: Path, panel_hostname: str = None):
    panel_hostname = panel_hostname or hostname
    for name in (hostname, panel_hostname):
        if len(name) > 253 or "." not in name or not all(re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label) for label in name.split(".")):
            raise ValueError("Use a DNS hostname without a scheme, port, or path")
    destination = destination.resolve()
    if destination.exists():
        raise ValueError("Destination already exists; use a new directory to avoid replacing keys")
    if not (panel / "package.json").is_file():
        raise ValueError("Panel checkout is missing")
    destination.mkdir(mode=0o700, parents=True)
    origin = "https://" + hostname
    panel_origin = "https://" + panel_hostname
    split = panel_hostname != hostname
    database = "autotable_staging_" + secrets.token_hex(8)
    configuration = json.loads((ROOT / "configs/production.json").read_text())
    configuration["redis"] = {**configuration.get("redis", {}), "host": "redis", "port": "6379", "password": ""}
    configuration["panel"] = {"host": panel_origin}
    configuration["corsWhitelist"] = [panel_origin]
    configuration["migrationEnabled"] = False
    configuration["audit"] = {"logRetentionDays": 30}
    values = {
        "NODE_ENV": "production", "PORT_NUMBER": "4000", "COLLECTION_NAME": database,
        "MONGO_URI_BASE": "REPLACE_WITH_STAGING_REPLICA_SET_URI/", "MONGO_URI_SUFFIX": "?replicaSet=REPLACE",
        "JWT_SECRET": secrets.token_hex(40), "TENANT_JWT_SECRET": secrets.token_hex(40),
        "EXTERNAL_API_CREDENTIAL_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
        "MANAGEMENT_MFA_ENCRYPTION_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
        "REDIS_PASSWORD": secrets.token_hex(32),
        "MANAGEMENT_SSO_ENCRYPTION_KEY": "", "MANAGEMENT_SSO_CALLBACK_URL": "",
        "MANAGEMENT_SSO_PANEL_URL": "", "MANAGEMENT_SSO_ALLOWED_HOSTS": "",
        "COLLABORATION_MEMBERS_ENABLED": "false", "COLLABORATION_INVITATIONS_ENABLED": "false", "COLLABORATION_RECOVERY_ENABLED": "false",
        "PASSWORD_RESET_ENABLED": "false",
        "AUTOTABLE_CONFIG_FILE": "/run/autotable/staging.json", "FRONTEND_URL": panel_origin, "BACKEND_BASE_URL": origin,
    }
    compose = {
        "STAGING_PROJECT_NAME": "autotable-staging-" + secrets.token_hex(4),
        "STAGING_DIRECTORY": str(destination), "BACKEND_DIRECTORY": str(ROOT), "PANEL_DIRECTORY": str(panel.resolve()),
        "STAGING_HOSTNAME": hostname, "STAGING_BIND_ADDRESS": "127.0.0.1", "STAGING_HTTPS_PORT": "8443",
        "STAGING_PANEL_HOSTNAME": panel_hostname, "STAGING_PANEL_ORIGIN": panel_origin,
        "STAGING_API_URL": origin + "/api/v1" if split else "/api/v1",
        "STAGING_EDGE_TEMPLATE": str(ROOT / "deploy/staging" / ("edge-split.conf.template" if split else "edge.conf.template")),
        "STAGING_REDIS_PASSWORD": values["REDIS_PASSWORD"],
        "PANEL_RELEASE": subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=panel, text=True).strip(),
    }
    for name, content in {
        "api.env": "".join(key + "=" + json.dumps(value).replace("$", "$$") + "\n" for key, value in values.items()),
        "compose.env": "".join(key + "=" + json.dumps(value).replace("$", "$$") + "\n" for key, value in compose.items()),
        "staging.json": json.dumps(configuration, indent=2) + "\n",
        "manifest.json": json.dumps({"hostname": hostname, "panelHostname": panel_hostname, "database": database, "deployed": False, "ssoEnabled": False,
            "backendHead": subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip(),
            "panelHead": compose["PANEL_RELEASE"],
            "backendDirty": bool(subprocess.check_output(["git", "status", "--porcelain"], cwd=ROOT)),
            "panelDirty": bool(subprocess.check_output(["git", "status", "--porcelain"], cwd=panel))}, indent=2) + "\n",
    }.items():
        path = destination / name
        descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644 if name=="staging.json" else 0o600)
        with os.fdopen(descriptor, "w") as target:
            target.write(content)
    return destination

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--directory", type=Path, required=True)
    parser.add_argument("--hostname", required=True)
    parser.add_argument("--panel-hostname", help="Separate HTTPS panel hostname; defaults to the API hostname")
    parser.add_argument("--panel", type=Path, default=ROOT.parent / "tenantPanel")
    args = parser.parse_args()
    try:
        result = prepare(args.directory, args.hostname, args.panel, panel_hostname=args.panel_hostname)
    except ValueError as error:
        parser.error(str(error))
    print(f"Prepared private staging files in {result}. Set staging Mongo URI and TLS files before starting. Nothing deployed.")

if __name__ == "__main__":
    main()
