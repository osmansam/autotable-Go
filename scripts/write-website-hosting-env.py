#!/usr/bin/env python3
"""Validate the production native-hosting preset and append Compose-safe settings."""
import argparse
import json
import os
from pathlib import Path
import re
import sys

KEYS = (
    "AUTOTABLE_DOMAINS_ENABLED", "AUTOTABLE_DOMAIN_TARGETS", "AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS",
    "NATIVE_VERCEL_TOKEN", "WEBSITE_RUNTIME_TOKEN",
)


def require(condition, message):
    if not condition:
        sys.exit(message)


def nonempty(value):
    return isinstance(value, str) and bool(value.strip())


def object_id(value):
    return isinstance(value, str) and re.fullmatch(r"[0-9a-fA-F]{24}", value) and value != "0" * 24


def rows(settings, key):
    try:
        value = json.loads(settings[key])
    except (ValueError, TypeError):
        sys.exit(key + " must be configured as a JSON array")
    require(isinstance(value, list) and value and all(isinstance(row, dict) for row in value),
            key + " must be a nonempty JSON array of objects")
    return value


def validate(settings):
    require(settings["AUTOTABLE_DOMAINS_ENABLED"] in ("true", "false"),
            "AUTOTABLE_DOMAINS_ENABLED must be true or false")
    for key, value in settings.items():
        require("\n" not in value and "\r" not in value, key + " must be a single-line repository secret")
    if settings["AUTOTABLE_DOMAINS_ENABLED"] == "false":
        return
    targets = rows(settings, "AUTOTABLE_DOMAIN_TARGETS")
    runtimes = rows(settings, "AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS")
    require(nonempty(settings["NATIVE_VERCEL_TOKEN"]), "NATIVE_VERCEL_TOKEN is required for native hosting")
    require(len(settings["WEBSITE_RUNTIME_TOKEN"]) >= 32, "Website runtime credentials must be at least 32 characters")
    require(settings["NATIVE_VERCEL_TOKEN"] != settings["WEBSITE_RUNTIME_TOKEN"],
            "Native provider and website runtime credentials must be distinct")
    by_id, tenants = {}, set()
    target_keys = {"id", "provider", "projectId", "teamId", "teamSlug", "tokenEnv", "allTenants", "tenantIds", "baseDomains"}
    for target in targets:
        require(not (target.keys() - target_keys), "Unknown AUTOTABLE_DOMAIN_TARGETS field")
        require(all(nonempty(target.get(key)) for key in ("id", "projectId")) and target.get("provider") == "vercel",
                "Invalid AUTOTABLE_DOMAIN_TARGETS identity or provider")
        require(target.get("tokenEnv") == "NATIVE_VERCEL_TOKEN",
                "AUTOTABLE_DOMAIN_TARGETS tokenEnv must be NATIVE_VERCEL_TOKEN")
        require(all(isinstance(target.get(key, ""), str) for key in ("teamId", "teamSlug")), "Invalid domain target team")
        shared = target.get("allTenants", False)
        require(isinstance(shared, bool), "Domain target allTenants must be boolean")
        tenant_ids = target.get("tenantIds")
        if tenant_ids is None:
            tenant_ids = []
        require(isinstance(tenant_ids, list) and all(object_id(value) for value in tenant_ids), "Invalid domain target tenantIds")
        require((shared and len(targets) == 1 and not tenant_ids) or (not shared and bool(tenant_ids)),
                "Shared domain target must be exclusive; scoped targets require tenantIds")
        require(target["id"] not in by_id, "Duplicate domain target ID")
        by_id[target["id"]] = target
        for tenant in tenant_ids:
            tenant = tenant.lower()
            require(tenant not in tenants, "Each domain tenant must have one deployment target")
            tenants.add(tenant)
        bases = target.get("baseDomains")
        require(isinstance(bases, list) and bases and all(nonempty(base) and not any(char in base for char in "/:@* ") for base in bases),
                "Invalid platform baseDomains")
    runtime_ids = set()
    runtime_keys = {"id", "targetId", "tenantId", "tokenEnv", "allTenants"}
    for runtime in runtimes:
        require(not (runtime.keys() - runtime_keys), "Unknown AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS field")
        require(all(nonempty(runtime.get(key)) for key in ("id", "targetId")), "Invalid runtime credential identity")
        require(runtime["id"] not in runtime_ids, "Duplicate runtime credential ID")
        runtime_ids.add(runtime["id"])
        require(runtime.get("tokenEnv") == "WEBSITE_RUNTIME_TOKEN",
                "AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS tokenEnv must be WEBSITE_RUNTIME_TOKEN")
        require(runtime["targetId"] in by_id, "Runtime credential references an unknown targetId")
        target = by_id[runtime["targetId"]]
        shared = runtime.get("allTenants", False)
        require(isinstance(shared, bool), "Runtime allTenants must be boolean")
        tenant = runtime.get("tenantId")
        require(tenant is None or tenant == "0" * 24 or object_id(tenant), "Invalid runtime tenantId")
        require((shared and target.get("allTenants", False)) or
                (not shared and object_id(tenant) and (target.get("allTenants", False) or tenant.lower() in [value.lower() for value in target.get("tenantIds", [])])),
                "Invalid runtime credential tenant binding")
    # This CI preset deliberately has one runtime secret. Reusing it for multiple
    # principals is rejected by the backend, so fail before shipping that configuration.
    require(len(runtimes) == 1, "This deployment preset requires one unique website runtime credential")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", default=".env")
    args = parser.parse_args()
    settings = {key: os.environ.get("DEPLOY_" + key, "") for key in KEYS}
    settings["AUTOTABLE_DOMAINS_ENABLED"] = settings["AUTOTABLE_DOMAINS_ENABLED"] or "false"
    validate(settings)
    lines = [key + "=" + json.dumps(value, ensure_ascii=False).replace("$", "$$") + "\n" for key, value in settings.items()]
    with Path(args.output).open("a", encoding="utf-8") as output:
        output.writelines(lines)


if __name__ == "__main__":
    main()
