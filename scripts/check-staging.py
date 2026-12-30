#!/usr/bin/env python3
"""Check a prepared staging bundle offline. Never start or deploy services."""
import argparse
import base64
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import parse_qsl, urlsplit

ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ROOT / "deploy/staging/compose.yml"
PENDING = [
    "Hosting account, CPU architecture, access owner and firewall approval",
    "Public DNS, external TLS trust and certificate-renewal monitoring",
    "Separate Mongo replica set, least-privilege access and live readiness",
    "Encrypted backups of database, uploaded files and deployment encryption keys; off-host restore rehearsal",
    "Monitoring, bounded log retention, incident owner and hosted MFA/upload acceptance",
    "Real identity provider and hosted callback verification before enabling SSO",
]


def read_env(path):
    # Deliberately accept the generator's quoted JSON format, never shell syntax.
    values = {}
    for line in path.read_text().splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        key, value = line.split("=", 1)
        if not re.fullmatch(r"[A-Z][A-Z0-9_]*", key) or key in values:
            raise ValueError("Invalid environment entry")
        decoded = json.loads(value)
        if not isinstance(decoded, str) or any(char in decoded for char in "\r\n\x00"):
            raise ValueError("Invalid environment value")
        values[key] = decoded.replace("$$", "$")
    return values


def command(*args, env=None):
    return subprocess.run(args, capture_output=True, timeout=30, env=env)


def public_hostname(hostname):
    if len(hostname) > 253 or "." not in hostname:
        return False
    if not all(re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label) for label in hostname.split(".")):
        return False
    reserved = ("test", "invalid", "localhost", "local", "internal", "example", "example.com", "example.net", "example.org")
    if any(hostname == name or hostname.endswith("." + name) for name in reserved):
        return False
    try:
        ipaddress.ip_address(hostname)
    except ValueError:
        return True
    return False


def mongo_configured(api):
    base, suffix, database = (api[name] for name in ["MONGO_URI_BASE", "MONGO_URI_SUFFIX", "COLLECTION_NAME"])
    if "REPLACE" in base + suffix or not base.endswith("/"):
        return False
    base_uri = urlsplit(base)
    uri = urlsplit(base + database + suffix)
    if base_uri.scheme not in ("mongodb", "mongodb+srv") or not base_uri.netloc or base_uri.path != "/" or base_uri.query or base_uri.fragment:
        return False
    if uri.path != "/" + database or uri.fragment or (suffix and not suffix.startswith("?")):
        return False
    pairs = [(key.lower(), value.lower()) for key, value in parse_qsl(uri.query, keep_blank_values=True)]
    options = dict(pairs)
    if len(options) != len(pairs):
        return False
    if base_uri.scheme == "mongodb" and not options.get("replicaset"):
        return False
    tls_options = [options[key] for key in ("tls", "ssl") if key in options]
    if any(value != "true" for value in tls_options) or (base_uri.scheme == "mongodb" and not tls_options):
        return False
    return not any(options.get(key, "false") != "false" for key in ("tlsinsecure", "tlsallowinvalidcertificates", "tlsallowinvalidhostnames"))


def tls_configured(directory, hostname):
    certificate, key = str(directory / "tls.crt"), str(directory / "tls.key")
    checks = [
        ("openssl", "x509", "-in", certificate, "-noout", "-checkend", "1209600"),
        ("openssl", "verify", "-purpose", "sslserver", "-verify_hostname", hostname, "-untrusted", certificate, certificate),
    ]
    if any(command(*args).returncode for args in checks):
        return False
    cert_public = command("openssl", "x509", "-in", certificate, "-pubkey", "-noout")
    key_public = command("openssl", "pkey", "-in", key, "-passin", "pass:", "-pubout")
    return not cert_public.returncode and not key_public.returncode and cert_public.stdout == key_public.stdout


def check(directory):
    report = {"configurationPassed": False, "hostedVerified": False, "ssoEnabled": None, "checks": [], "pendingHostedChecks": PENDING}

    def add(identifier, message, action):
        try:
            passed = bool(action())
        except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
            passed = False
        report["checks"].append({"id": identifier, "passed": passed, "message": message})
        return passed

    try:
        api = read_env(directory / "api.env")
        compose = read_env(directory / "compose.env")
        config = json.loads((directory / "staging.json").read_text())
        if not isinstance(config, dict):
            raise ValueError("Invalid configuration")
    except (OSError, ValueError):
        add("bundle", "Provide readable generated api.env, compose.env and staging.json; retain quoted string values and unique keys.", lambda: False)
        return report

    def permissions():
        if directory.is_symlink() or directory.stat().st_mode & 0o077:
            return False
        for name in ("api.env", "compose.env", "tls.key"):
            path = directory / name
            if path.is_symlink() or not path.is_file() or path.stat().st_mode & 0o077:
                return False
        for name in ("staging.json", "tls.crt"):
            path = directory / name
            if path.is_symlink() or not path.is_file() or path.stat().st_mode & 0o022:
                return False
        return True

    add("permissions", "Use a private bundle directory and private environment/key files; reject symlinks and group/world-writable configuration.", permissions)
    hostname = compose.get("STAGING_HOSTNAME", "")
    panel_hostname = compose.get("STAGING_PANEL_HOSTNAME", hostname)
    split = panel_hostname != hostname
    add("hostname", "Set real API/panel DNS hostnames; reserved/local names and IP literals are unsuitable for this hosted bundle.", lambda: public_hostname(hostname) and public_hostname(panel_hostname))
    origin = "https://" + hostname
    panel_origin = "https://" + panel_hostname
    add("origins", "Match canonical HTTPS API/panel origins and allow only the panel in CORS; disable migration.", lambda: api["NODE_ENV"] == "production" and api["PORT_NUMBER"] == "4000" and api["AUTOTABLE_CONFIG_FILE"] == "/run/autotable/staging.json" and api["BACKEND_BASE_URL"] == origin and api["FRONTEND_URL"] == config["panel"]["host"] == panel_origin and config["corsWhitelist"] == [panel_origin] and config["migrationEnabled"] is False)
    add("database", "Keep the generated isolated autotable_staging_* database name; separately confirm cluster isolation with its owner.", lambda: bool(re.fullmatch(r"autotable_staging_[0-9a-f]{16}", api["COLLECTION_NAME"])))
    add("mongo", "Replace Mongo placeholders with a replica-set or SRV URI using verified TLS; no TLS bypass or duplicate options.", lambda: mongo_configured(api))

    def keys():
        names = ("JWT_SECRET", "TENANT_JWT_SECRET", "MANAGEMENT_MFA_ENCRYPTION_KEY", "EXTERNAL_API_CREDENTIAL_KEY", "REDIS_PASSWORD")
        values = [api[name] for name in names]
        return all(len(value) >= 32 for value in values) and len(set(values)) == len(values) and all(len(base64.b64decode(api[name], validate=True)) == 32 for name in names[2:4])

    add("keys", "Retain independent JWT, MFA, external-credential and Redis keys with expected lengths; store backups separately from the database.", keys)
    add("redis", "Match API and Compose Redis credentials and use the internal redis:6379 service.", lambda: api["REDIS_PASSWORD"] == compose["STAGING_REDIS_PASSWORD"] and config["redis"]["host"] == "redis" and config["redis"]["port"] == "6379" and not config["redis"].get("password"))
    report["ssoEnabled"] = any(api.get(name) for name in ("MANAGEMENT_SSO_ENCRYPTION_KEY", "MANAGEMENT_SSO_CALLBACK_URL", "MANAGEMENT_SSO_PANEL_URL", "MANAGEMENT_SSO_ALLOWED_HOSTS"))
    add("sso-disabled", "Leave all four MANAGEMENT_SSO_* settings empty during initial hosted acceptance.", lambda: all(api[name] == "" for name in ("MANAGEMENT_SSO_ENCRYPTION_KEY", "MANAGEMENT_SSO_CALLBACK_URL", "MANAGEMENT_SSO_PANEL_URL", "MANAGEMENT_SSO_ALLOWED_HOSTS")))
    add("tls", "Provide matching unencrypted TLS key/full chain, covering both hostnames for at least 14 days, trusted by this machine's OpenSSL store.", lambda: all(tls_configured(directory, name) for name in {hostname, panel_hostname}))

    def compose_model():
        if Path(compose["STAGING_DIRECTORY"]).resolve() != directory.resolve():
            return False
        project = compose["STAGING_PROJECT_NAME"]
        if not re.fullmatch(r"autotable-staging-[0-9a-f]{8}", project):
            return False
        env = {key: value for key, value in os.environ.items() if key not in compose and not key.startswith(("STAGING_", "COMPOSE_"))}
        result = command("docker", "compose", "--project-name", project, "--env-file", str(directory / "compose.env"), "-f", str(COMPOSE), "config", "--format", "json", env=env)
        if result.returncode:
            return False
        model = json.loads(result.stdout)
        services = model["services"]
        if set(services) != {"api", "redis", "panel", "edge", "csp-reports"} or model["name"] != project:
            return False
        if services["api"]["environment"] != api:
            return False
        arguments = services["panel"]["build"]["args"]
        expected_url = origin + "/api/v1" if split else "/api/v1"
        if arguments["VITE_API_URL"] != expected_url or arguments["VITE_RUNTIME_APP_URL"] != panel_origin:
            return False
        if services["edge"]["environment"]["STAGING_PANEL_HOSTNAME"] != panel_hostname:
            return False
        template = next(v["source"] for v in services["edge"]["volumes"] if v["target"] == "/etc/nginx/templates/default.conf.template")
        expected_template = ROOT / "deploy/staging" / ("edge-split.conf.template" if split else "edge.conf.template")
        if Path(template).resolve() != expected_template:
            return False
        for name, service in services.items():
            if service.get("logging") != {"driver": "json-file", "options": {"max-size": "5m", "max-file": "2"}}:
                return False
            if name != "edge" and service.get("ports"):
                return False
        ports = services["edge"]["ports"]
        # Initial trial stays behind an SSH tunnel; public binding is a later operator decision.
        return len(ports) == 1 and ports[0]["host_ip"] == "127.0.0.1" and int(ports[0]["published"]) in (443, 8443) and int(ports[0]["target"]) == 443 and model["networks"]["private"]["internal"] is True

    add("compose", "Resolve the exact five-service Compose file, matching API environment, bounded logs and a loopback-only edge on 443/8443; Docker daemon access is unnecessary.", compose_model)
    report["configurationPassed"] = all(row["passed"] for row in report["checks"])
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--directory", type=Path, required=True, help="Private directory produced by prepare-staging.py")
    parser.add_argument("--json", action="store_true", help="Print a sanitized machine-readable report")
    args = parser.parse_args()
    report = check(args.directory.absolute())
    if args.json:
        print(json.dumps(report, indent=2))
    else:
        for row in report["checks"]:
            print(("PASS" if row["passed"] else "BLOCKED") + " " + row["id"] + ": " + row["message"])
        print("Offline configuration checks " + ("passed." if report["configurationPassed"] else "blocked."))
        print("Hosted verification remains pending. Nothing deployed; no remote services contacted.")
        for item in report["pendingHostedChecks"]:
            print("PENDING " + item)
    return 0 if report["configurationPassed"] else 1


if __name__ == "__main__":
    sys.exit(main())
