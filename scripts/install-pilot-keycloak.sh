#!/usr/bin/env bash
# Cache a verified official distribution; never configure or start a hosted IdP.
set -euo pipefail
pilot_root="$(cd "$(dirname "$0")/.." && pwd)"
pilot_cache="$pilot_root/.tools/security-pilot"
pilot_version=26.8.4
pilot_digest=2668ac3b86df262d3ee1356ab90610606d2648ef7f0cce7b718d62be52e9f9cd
pilot_archive="$pilot_cache/keycloak-$pilot_version.tar.gz"
pilot_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d ' ' -f 1
  else shasum -a 256 "$1" | cut -d ' ' -f 1
  fi
}
mkdir -p "$pilot_cache"
if [[ ! -f "$pilot_archive" ]]; then
  pilot_download="$(mktemp "$pilot_cache/download.XXXXXX")"
  trap 'rm -f "$pilot_download"' EXIT
  curl --fail --location --silent --show-error --max-time 180 \
    "https://github.com/keycloak/keycloak/releases/download/$pilot_version/keycloak-$pilot_version.tar.gz" \
    --output "$pilot_download"
  pilot_observed="$(pilot_sha256 "$pilot_download")"
  [[ "$pilot_observed" == "$pilot_digest" ]] || { echo 'Keycloak archive digest mismatch; nothing installed.' >&2; exit 1; }
  mv "$pilot_download" "$pilot_archive"
fi
pilot_observed="$(pilot_sha256 "$pilot_archive")"
[[ "$pilot_observed" == "$pilot_digest" ]] || { echo 'Cached Keycloak archive digest mismatch.' >&2; exit 1; }
if [[ ! -d "$pilot_cache/keycloak-$pilot_version" ]]; then
  tar -xzf "$pilot_archive" -C "$pilot_cache"
fi
printf 'Verified local test provider: %s\n' "$pilot_cache/keycloak-$pilot_version"
