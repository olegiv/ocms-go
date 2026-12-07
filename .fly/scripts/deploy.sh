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

# Fly's proxy can put the address a request arrived on last in
# X-Forwarded-For. Every address the app's hostname resolves to must be in
# OCMS_TRUSTED_PROXIES, or all visitors resolve to that one public address,
# and a single Sentinel auto-ban locks them all out. Check the committed
# fly.toml before building anything.
echo "==> Checking OCMS_TRUSTED_PROXIES against ${APP_NAME}.fly.dev..."
TRUSTED_PROXIES=$(sed -n "s/^[[:space:]]*OCMS_TRUSTED_PROXIES[[:space:]]*=[[:space:]]*'\([^']*\)'.*/\1/p" fly.toml)
PUBLIC_ADDRESSES=$({ dig +short A "${APP_NAME}.fly.dev"; dig +short AAAA "${APP_NAME}.fly.dev"; } |
    grep -E '^[0-9.]+$|^[0-9a-fA-F:]+$' || true)
if [[ -z "$PUBLIC_ADDRESSES" ]]; then
    echo "ERROR: could not resolve ${APP_NAME}.fly.dev (is dig installed?) to check OCMS_TRUSTED_PROXIES" >&2
    exit 1
fi
for address in $PUBLIC_ADDRESSES; do
    if [[ ",${TRUSTED_PROXIES// /}," != *",${address},"* ]]; then
        echo "ERROR: ${APP_NAME}.fly.dev resolves to ${address}, which OCMS_TRUSTED_PROXIES in fly.toml does not list." >&2
        echo "       Every visitor could then share that address. Add it (docs/demo-deployment.md) and commit before deploying." >&2
        exit 1
    fi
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
for ((attempt = 1; attempt <= 12; attempt++)); do
    PUBLIC_STATUS=$(curl --silent --show-error --output /dev/null --max-time 10 \
        --write-out '%{http_code}' "$PUBLIC_URL" 2>"$PUBLIC_ERROR" || true)
    if [[ "$PUBLIC_STATUS" == "200" ]]; then
        break
    fi
    if ((attempt < 12)); then
        sleep 5
    fi
done
if [[ "$PUBLIC_STATUS" != "200" ]]; then
    if [[ -z "$PUBLIC_STATUS" || "$PUBLIC_STATUS" == "000" ]]; then
        echo "ERROR: ${PUBLIC_URL} did not respond after the deploy: $(cat "$PUBLIC_ERROR")" >&2
    else
        echo "ERROR: ${PUBLIC_URL} answered HTTP ${PUBLIC_STATUS} after the deploy" >&2
    fi
    if [[ "$PUBLIC_STATUS" == "403" ]]; then
        echo "       A 403 'Access denied' is a Sentinel ban on the address this check came from:" >&2
        echo "       look for this machine's public IP, or a manual range, in the Sentinel ban list." >&2
    fi
    echo "       The new release is live; it was not rolled back. Recent logs:" >&2
    fly logs -a "$APP_NAME" --no-tail | tail -30 >&2 || true
    exit 1
fi

echo ""
echo "==> Deployment complete!"
echo "    App URL: https://${APP_NAME}.fly.dev"
echo "    Admin:   https://${APP_NAME}.fly.dev/admin"
echo ""

if [[ "$SHOW_LOGS" == true ]] || [[ "$DO_RESET" == true ]]; then
    echo "==> Recent logs:"
    fly logs -a "$APP_NAME" --no-tail | tail -30
fi
