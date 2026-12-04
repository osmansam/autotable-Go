#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
# The launcher creates and proves ownership of a fresh local replica set.
bash scripts/test-project-domains-mongo-integration.sh --fixture python3 scripts/run-project-domain-acceptance.py
