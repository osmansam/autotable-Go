#!/usr/bin/env bash
# Run only against the owned fixture started by run-project-domain-acceptance.sh.
set -euo pipefail
cd "$(dirname "$0")/../.."
: "${DOMAIN_ACCEPTANCE_DIR:?set the task-owned acceptance artifact directory}"
domain_website="${DOMAIN_WEBSITE_ROOT:-../ozmishow-nextjs}"
cd "$domain_website"
node --import tsx scripts/load-native-domain-routing.ts
