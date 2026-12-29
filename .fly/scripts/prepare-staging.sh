#!/bin/bash
# Copyright (c) 2025-2026 Oleg Ivanchenko
# SPDX-License-Identifier: GPL-3.0-or-later

# Prepare one private workspace for the owner-run staging procedure.
# stdout is just the directory name. No app or machine is changed.
set -euo pipefail
umask 077

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
PROFILES=${OCMS_FLY_CONFIG_DIR:-$ROOT/../ocms-deploy-private}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/ocms-fly-staging.XXXXXXXX")
WORK=$(cd "$WORK" && pwd -P)
trap 'rm -rf -- "$WORK"' EXIT
for file in fly.staging.toml fly.staging.bootstrap.toml; do
    if [[ ! -f "$PROFILES/$file" || ! -r "$PROFILES/$file" ]]; then
        echo "Missing private staging profile: $PROFILES/$file" >&2
        exit 1
    fi
    cat "$PROFILES/$file" > "$WORK/$file"
    flyctl config validate --strict --config "$WORK/$file" >&2
done

# The bootstrap shares the public app's data, but must have no public routes.
# Check both profiles before even the first installation creates resources.
cd "$WORK"
public=$(flyctl config show --local --config "$WORK/fly.staging.toml")
bootstrap=$(flyctl config show --local --config "$WORK/fly.staging.bootstrap.toml")
if ! printf '%s\n%s\n' "$public" "$bootstrap" | jq -se '
    length == 2 and
    (.[0] as $p | .[1] as $b |
        ($p.app | test("^[a-z0-9][a-z0-9-]*[a-z0-9]$")) and
        $p.app != "example-ocms-staging" and
        $p.app == $b.app and $p.primary_region == $b.primary_region and
        $p.mounts == $b.mounts and ($p.mounts | length) == 1 and
        $p.mounts[0].destination == "/app/data" and
        all(.[]; .env.OCMS_SITE_URL == ("https://" + .app + ".fly.dev") and
            .env.OCMS_DEMO_MODE == "false" and .env.OCMS_REQUIRE_MFA == "true") and
        $p.http_service.force_https == true and $p.env.OCMS_ENV == "staging" and
        $p.env.OCMS_DO_SEED == "false" and $p.env.OCMS_OAUTH_ENABLED == "true" and
        ($b.http_service == null) and (($b.services // []) | length == 0) and
        $b.env.OCMS_ENV == "development" and $b.env.OCMS_DO_SEED == "true" and
        $b.env.OCMS_OAUTH_ENABLED == "false" and $b.env.OCMS_AI_DISABLED == "true")
' >/dev/null; then
    echo "Check the staging app, volume, URL, MFA, bootstrap isolation and public profile." >&2
    exit 1
fi

git -C "$ROOT" rev-parse --verify HEAD > revision
mkdir source
git -C "$ROOT" archive --format=tar "$(cat revision)" -- . ':(exclude)fly*.toml' | tar -xf - -C source
trap - EXIT
printf '%s\n' "$WORK"
