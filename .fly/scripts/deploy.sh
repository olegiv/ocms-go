#!/bin/bash
# Copyright (c) 2025-2026 Oleg Ivanchenko
# SPDX-License-Identifier: GPL-3.0-or-later

# Deploy oCMS to Fly.io
# Usage: ./deploy.sh [--reset] [--logs]
#   --reset: Reset database and uploads after deployment (triggers fresh seeding)
#   --logs:  Show logs after deployment

set -e

APP_NAME="ocms-demo"
IMAGE_NAME="ocms-test"
SHOW_LOGS=false
DO_RESET=false

# Parse arguments
for arg in "$@"; do
    case $arg in
        --reset)
            DO_RESET=true
            ;;
        --logs)
            SHOW_LOGS=true
            ;;
        --help|-h)
            echo "Usage: $0 [--reset] [--logs]"
            echo ""
            echo "Options:"
            echo "  --reset  Reset database and uploads (fresh seeding)"
            echo "  --logs   Show logs after deployment"
            echo "  --help   Show this help message"
            exit 0
            ;;
        *)
            echo "Unknown option: $arg"
            echo "Use --help for usage information"
            exit 1
            ;;
    esac
done

# Use one committed snapshot for the image and the Fly configuration. The
# live checkout may contain site modules synced into custom/modules/.
REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
COMMIT=$(git -C "$REPO_ROOT" rev-parse --verify HEAD)
GIT_VERSION=$(git -C "$REPO_ROOT" describe --tags --always "$COMMIT")
GIT_COMMIT=$(git -C "$REPO_ROOT" rev-parse --short "$COMMIT")
BUILD_TIME=$(date -u +"%Y-%m-%dT%H:%M:%SZ")

CONTEXT=$(mktemp -d "${TMPDIR:-/tmp}/ocms-fly-demo.XXXXXXXX")
trap 'rm -rf -- "$CONTEXT"' EXIT
(
    set -o pipefail
    git -C "$REPO_ROOT" archive --format=tar "$COMMIT" | tar -xf - -C "$CONTEXT"
)
cd "$CONTEXT"

# Fly's proxy puts the address a request arrived on (the app's shared IPv4 or
# dedicated IPv6) last in X-Forwarded-For. Each of them must be in
# OCMS_TRUSTED_PROXIES, or the visitors arriving on an unlisted one resolve to
# that one public address, and a single Sentinel auto-ban locks them all out.
# Entries are compared as exact text, as dig prints them: a covering CIDR does
# not count. Check the committed fly.toml before building anything.
echo "==> Checking OCMS_TRUSTED_PROXIES against ${APP_NAME}.fly.dev..."
# Only the [env] table configures the app; the same key elsewhere (say,
# [build.args]) must not satisfy the check.
TRUSTED_PROXIES=$(awk '
    /^[[:space:]]*\[/ { in_env = ($0 ~ /^[[:space:]]*\[env\][[:space:]]*$/); next }
    in_env && /^[[:space:]]*OCMS_TRUSTED_PROXIES[[:space:]]*=/ {
        value = $0
        sub(/^[^=]*=[[:space:]]*/, "", value)
        if (value ~ /^["\047]/) { sub(/^["\047]/, "", value); sub(/["\047].*$/, "", value); print value }
    }' fly.toml)
if [[ -z "$TRUSTED_PROXIES" ]]; then
    echo "ERROR: could not read OCMS_TRUSTED_PROXIES from fly.toml [env] (expected a quoted, comma-separated list)" >&2
    exit 1
fi
for family in A AAAA; do
    # A failed lookup must not pass as a family without addresses: the demo
    # serves both, and an unchecked family is the gap this check closes.
    if ! ANSWER=$(dig +noall +comments +answer "$family" "${APP_NAME}.fly.dev") ||
        ! grep -q 'status: NOERROR' <<<"$ANSWER"; then
        echo "ERROR: the ${family} lookup for ${APP_NAME}.fly.dev failed (is dig installed?)" >&2
        grep 'status:' <<<"$ANSWER" >&2 || true
        exit 1
    fi
    ADDRESSES=$(awk -v type="$family" '$4 == type { print $5 }' <<<"$ANSWER")
    if [[ -z "$ADDRESSES" ]]; then
        echo "ERROR: ${APP_NAME}.fly.dev has no ${family} record; the demo serves IPv4 and IPv6" >&2
        exit 1
    fi
    for address in $ADDRESSES; do
        if [[ ",${TRUSTED_PROXIES// /}," != *",${address},"* ]]; then
            echo "ERROR: ${APP_NAME}.fly.dev resolves to ${address}, which OCMS_TRUSTED_PROXIES in fly.toml does not list exactly." >&2
            echo "       Visitors arriving on it could share that address. Add it (docs/demo-deployment.md) and commit before deploying." >&2
            exit 1
        fi
    done
done

echo "==> Building Docker image (version: ${GIT_VERSION})..."
BUILD_ARGS=(
    --build-arg "VERSION=${GIT_VERSION}"
    --build-arg "GIT_COMMIT=${GIT_COMMIT}"
    --build-arg "BUILD_TIME=${BUILD_TIME}"
    --platform linux/amd64
    -t "$IMAGE_NAME"
)
if [[ "$DO_RESET" == true ]]; then
    # Force rebuild without cache when resetting to ensure latest code
    docker build --no-cache "${BUILD_ARGS[@]}" .
else
    docker build "${BUILD_ARGS[@]}" .
fi

echo "==> Deploying to Fly.io..."
fly deploy --local-only --image "$IMAGE_NAME"

if [[ "$DO_RESET" == true ]]; then
    echo "==> Ensuring machine is running..."
    # Trigger machine start via HTTP (auto-start on request)
    curl -s -o /dev/null "https://${APP_NAME}.fly.dev/health" || true
    sleep 5

    # Get machine ID (trim whitespace)
    MACHINE_ID=$(fly machines list -a "$APP_NAME" -q 2>/dev/null | head -1 | tr -d '[:space:]')
    if [[ -z "$MACHINE_ID" ]]; then
        echo "ERROR: Could not get machine ID"
        exit 1
    fi
    echo "==> Machine ID: $MACHINE_ID"

    echo "==> Running reset script..."
    fly ssh console -C "/app/scripts/reset-demo.sh" -a "$APP_NAME"

    echo "==> Restarting machine..."
    fly machines restart "$MACHINE_ID" -a "$APP_NAME"

    echo "==> Waiting for app to be ready..."
    sleep 15

    echo "==> Reset complete. Fresh seeding occurred on startup."
fi

# A deploy only counts when a visitor can load the site. Fly's health checks
# reach the machine from a different address, so they kept passing while
# Sentinel answered every visitor with 403 (6 December 2026).
PUBLIC_URL="https://${APP_NAME}.fly.dev/"
PUBLIC_ERROR="$CONTEXT/public-check.err"
echo "==> Checking the public homepage (up to 12 attempts, 5 seconds apart)..."
PUBLIC_STATUS=""
PUBLIC_RC=0
for ((attempt = 1; attempt <= 12; attempt++)); do
    PUBLIC_RC=0
    PUBLIC_STATUS=$(curl --silent --show-error --output /dev/null --max-time 10 \
        --write-out '%{http_code}' "$PUBLIC_URL" 2>"$PUBLIC_ERROR") || PUBLIC_RC=$?
    # curl prints the status it received even when the body then fails, so a
    # complete load needs a clean exit as well as 200.
    if [[ "$PUBLIC_RC" == 0 && "$PUBLIC_STATUS" == "200" ]]; then
        break
    fi
    if ((attempt < 12)); then
        sleep 5
    fi
done
if [[ "$PUBLIC_RC" != 0 || "$PUBLIC_STATUS" != "200" ]]; then
    if [[ "$PUBLIC_RC" != 0 ]]; then
        echo "ERROR: ${PUBLIC_URL} did not load after the deploy (HTTP ${PUBLIC_STATUS:-000}): $(cat "$PUBLIC_ERROR")" >&2
    else
        echo "ERROR: ${PUBLIC_URL} answered HTTP ${PUBLIC_STATUS} after the deploy" >&2
    fi
    if [[ "$PUBLIC_STATUS" == "403" ]]; then
        echo "       A 403 'Access denied' may be a Sentinel ban on the address this check came from:" >&2
        echo "       look for the public IP of the computer running deploy.sh, or a manual range, in the Sentinel ban list." >&2
    fi
    echo "       The new release is live; it was not rolled back. Recent logs:" >&2
    fly logs -a "$APP_NAME" --no-tail | tail -30 >&2 || true
    exit 1
fi

# Prove that the app sees each visitor's own address: send one uniquely tagged
# request and read the address the app resolved for it from its access log.
# It must be a public address outside OCMS_TRUSTED_PROXIES. A private address
# (the proxy peer, stale after a machine was replaced) or a trusted one (an
# app address) means every visitor shares that address. A missing record or
# unreadable logs fail the check too.
echo "==> Checking that the app resolves each visitor's own address..."
PROBE_ID=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
if [[ ! "$PROBE_ID" =~ ^[0-9a-f]{16}$ ]]; then
    echo "ERROR: could not generate a probe ID. The new release is live." >&2
    exit 1
fi
PROBE="deploy-probe-${PROBE_ID}"
curl --silent --output /dev/null --max-time 10 "${PUBLIC_URL}health/live?deploy_probe=${PROBE}" || true
# The access record can take a moment to reach fly logs: poll for up to 30s.
RESOLVED=""
RECENT_LOGS=""
LOGS_READ=false
for ((attempt = 1; attempt <= 6; attempt++)); do
    sleep 5
    if RECENT_LOGS=$(fly logs -a "$APP_NAME" --no-tail 2>&1); then
        LOGS_READ=true
        # The probe value ends at the space before HTTP/1.1, so the match is exact.
        RESOLVED=$(grep -F "deploy_probe=${PROBE} " <<<"$RECENT_LOGS" | grep -oE ' from [^ ]+' | tail -1 | sed 's/^ from //' || true)
        if [[ -n "$RESOLVED" ]]; then
            break
        fi
    fi
done
if [[ "$LOGS_READ" != true ]]; then
    echo "ERROR: could not read the Fly logs to check how the app sees visitors. The new release is live." >&2
    exit 1
fi
if [[ -z "$RESOLVED" ]]; then
    echo "ERROR: the probe request ${PROBE} is not in the Fly logs, so client addresses could not be checked." >&2
    echo "       The new release is live; check them by hand (docs/mcp-staging-fly.md, section 7). Recent logs:" >&2
    tail -30 <<<"$RECENT_LOGS" >&2
    exit 1
fi
SHARED_PATTERN='^(0\.|10\.|127\.|169\.254\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.|::$|::1$|f[cd]|fe[89ab])'
# The DNS check above put every app address in OCMS_TRUSTED_PROXIES, so the
# trusted list covers them.
if [[ "$RESOLVED" =~ $SHARED_PATTERN || ",${TRUSTED_PROXIES// /}," == *",${RESOLVED},"* ]]; then
    echo "ERROR: the app resolved this check's request to ${RESOLVED}, an address every visitor shares." >&2
    echo "       Update OCMS_TRUSTED_PROXIES in fly.toml (docs/demo-deployment.md). The new release is live." >&2
    exit 1
fi
echo "    The app resolved this check's request to ${RESOLVED}."

echo ""
echo "==> Deployment complete!"
echo "    App URL: https://${APP_NAME}.fly.dev"
echo "    Admin:   https://${APP_NAME}.fly.dev/admin"
echo ""

if [[ "$SHOW_LOGS" == true ]] || [[ "$DO_RESET" == true ]]; then
    echo "==> Recent logs:"
    fly logs -a "$APP_NAME" --no-tail | tail -30
fi
