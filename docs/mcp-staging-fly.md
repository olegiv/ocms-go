# Deploy MCP staging to Fly.io

Use a dedicated Fly app for MCP staging. This procedure creates resources
and deploys when run. Keep the public demo, its reset script and the
production site separate.

The latest verified runtime is `b58b7b51`, deployed 2026-11-08. The
[staging rollout](launch/r17-acceptance.md#staging-rollout-of-b58b7b51)
records the exact image, recovery snapshot, health, proxy, OAuth/MFA, CSP,
language and preview-link checks. The earlier
[editor rollout](launch/r17-acceptance.md#editor-preservation-staging-verification--2026-11-05)
records the image, recovery snapshot and passing status-only save. The
earlier
[translation-review rollout](launch/r17-acceptance.md#staging-translation-review-verification-on-be0e9cc3--2026-11-04)
records exact image identity, snapshot, health and preservation checks.
Normal dedicated Editor password/shared-MFA login passed; RU 43/6 and
DE 44/5 became Current against EN 27/7. The owner subsequently approved
and manually published the component on `be0e9cc3`. Final EN 27/9,
RU 43/7 and DE 44/6 are Published, both translations Current. See the
[publication record](launch/r17-acceptance.md#human-staging-publication-and-final-demo--2026-11-05).
Earlier client/dependency results in the
[R1.7 acceptance record](launch/r17-acceptance.md) retain their build scope;
the focused rollout did not rerun them. Required MFA remains enabled. The
[final follow-up](launch/r17-acceptance.md#final-native-and-cli-verification--2026-11-04)
passed native-initiated Desktop reconnect and authoring, both CLIs'
OAuth/bearer paths and scoped dependency revalidation on `ba044434` without
another deployment during that follow-up. Historical client tables retain
their original builds. Owner approval, publication and the final demo
walkthrough are complete. The launch article was saved as an unscheduled draft.

| File | Role |
|---|---|
| `fly.staging.bootstrap.toml` | Fresh app only: private first boot, seeding and MFA enrollment; no public service |
| `fly.staging.toml` | Normal staging: HTTPS, OAuth enabled, draft authoring default-off, MFA required, seeding/demo/DCR off |

Both sample profiles use the same app, process, 2 shared vCPU / 1 GB Machine and
1 GB volume. Go's memory limit is 800 MiB, leaving room for the runtime OS.
The bootstrap uses development mode solely for HTTP cookies on the private
loopback tunnel. The public profile switches to staging mode and secure
cookies. Dual-stack `[::]:8080` supports both Fly Proxy and the private 6PN
tunnel. There is no release command: oCMS migrates SQLite on startup on the
Machine that actually mounts the volume. The public service's readiness check
gates request routing; named top-level checks provide additional monitoring.
Use the app's Fly-managed HTTPS hostname for R1.1. A custom domain is optional;
this procedure requires no changes to the `ocms.tech` DNS zone.

Both profiles include an explicit, owner-reviewed public Claude registration
in `OCMS_OAUTH_PRE_REGISTERED_CLIENTS`. The Fly Machine received HTTP 403
when fetching Claude's metadata URL. The pin supplies only the verified
client identity and exact callback; login, MFA, S256 PKCE, consent and grant
revocation remain required. DCR stays disabled. Review the public identity
before changing the pin; see [OAuth client registration](oauth.md#client-metadata-and-registration).

## 1. Prepare the reviewed source

For a new staging deployment, copy both samples into the same private
directory. Existing operators should retain their verified profiles.

```bash
export OCMS_FLY_CONFIG_DIR="${OCMS_FLY_CONFIG_DIR:-$(cd .. && pwd)/ocms-deploy-private}"
mkdir -p -m 700 "$OCMS_FLY_CONFIG_DIR"
for file in fly.staging.toml fly.staging.bootstrap.toml; do
  (umask 077 && set -C && cat "$file.example" > "$OCMS_FLY_CONFIG_DIR/$file") || break
done
```

Choose a separate app name and set its HTTPS URL, primary region and
volume name in both files. Leave the bootstrap without public services.
Use Fly secrets for credentials. The prepare script accepts an alternate
absolute directory in `OCMS_FLY_CONFIG_DIR` and otherwise looks beside the
checkout in `ocms-deploy-private`.

Use a Bash terminal in the repository root. First finish review and your
separately approved R1.1 commit, including these files. These commands
deliberately reject `master`/`main` and uncommitted root changes. They contain
no commit or push operation. Pending wiki submodule edits do not enter the
build; the image context is an archive of tracked files from one commit,
excluding ignored local modules, credentials and working files.

```bash
bash
```

Run the following blocks in that Bash session. Keep it open through the
deployment; the exported variables are reused.

```bash
set -euo pipefail
command -v flyctl
command -v git
command -v openssl
command -v curl
command -v jq
command -v rg

STAGING_BRANCH="$(git branch --show-current)"
export STAGING_BRANCH
case "$STAGING_BRANCH" in
  ''|master|main) printf 'Use the reviewed R1.1 branch first.\n' >&2; exit 1 ;;
esac
test -z "$(git status --porcelain --untracked-files=all --ignore-submodules=all)"
scripts/test-gate.sh

STAGING_WORK="$(./.fly/scripts/prepare-staging.sh)"
trap 'rm -rf -- "$STAGING_WORK"' EXIT
STAGING_CONTEXT="$STAGING_WORK/source"
STAGING_REV="$(cat "$STAGING_WORK/revision")"
STAGING_PROFILE="$(flyctl config show --local --config "$STAGING_WORK/fly.staging.toml")"
STAGING_APP="$(jq -er '.app' <<<"$STAGING_PROFILE")"
STAGING_REGION="$(jq -er '.primary_region' <<<"$STAGING_PROFILE")"
STAGING_VOLUME="$(jq -er '.mounts[0].source' <<<"$STAGING_PROFILE")"
STAGING_HOST="$STAGING_APP.fly.dev"
STAGING_ORIGIN="https://$STAGING_HOST"
unset STAGING_PROFILE
export STAGING_WORK STAGING_CONTEXT STAGING_REV STAGING_APP STAGING_HOST STAGING_ORIGIN
printf 'Target %s in %s, volume %s\n' "$STAGING_APP" "$STAGING_REGION" "$STAGING_VOLUME"
printf 'Branch: %s\nCommit: %s\nBuild context: %s\n' \
  "$STAGING_BRANCH" "$STAGING_REV" "$STAGING_CONTEXT"
```

Confirm the displayed target before continuing. The helper checks both
profiles and archives the reviewed commit under `source/`. The private
profile snapshots sit beside that directory, outside the image context.
Keep this Bash session open to reuse those snapshots. Exiting cleans up
the temporary workspace. Repeat preparation after a profile change.

## 2. Create the separate app and volume

These are first-install commands. A name collision or existing staging
resources need inspection; do not substitute the demo app or rerun creation
blindly. Pick your organization slug from the list.

```bash
flyctl auth login
flyctl orgs list
printf 'Fly organization slug: '
IFS= read -r STAGING_ORG
test -n "$STAGING_ORG"
flyctl apps create "$STAGING_APP" --org "$STAGING_ORG" --network "$STAGING_APP"
flyctl volumes create "$STAGING_VOLUME" --app "$STAGING_APP" \
  --region "$STAGING_REGION" --size 1 --count 1
flyctl volumes list --app "$STAGING_APP"
flyctl ips list --app "$STAGING_APP"
```

There must be one new volume, not a production/demo volume or snapshot.
Public IPs are not needed for bootstrap. Absence of public service/port
configuration is the bootstrap ingress boundary. `--network` puts the app on
its own private network, so other apps in the organization (such as the
public demo) cannot reach the development-mode bootstrap over Fly's
private 6PN addresses.

## 3. Set and retain the secrets

Generate and save **two distinct random 64-character values** in your password
manager: a session secret and an MFA sealing key. Retain the MFA key with
your staging recovery information; losing or replacing it breaks enrolled
authenticators. Also generate a **bootstrap admin password** of at least 12
characters: the bootstrap seeds `admin@example.com` with it, never with the
documented default, and refuses to seed without it
(`OCMS_REQUIRE_SEED_ADMIN_PASSWORD`). Keep these values out of repository
files and transcripts.

Staging gets the production startup checks, so the public profile also
needs `OCMS_API_ALLOWED_CIDRS`: the addresses or CIDRs your API-key (bearer)
clients connect from. OAuth clients are not affected by it. The public
profile refuses to start without it.

This block reads hidden input directly from your terminal and sends it to
Fly on stdin. Staging the secrets does not deploy. Run it once for this new
app; reuse the same secrets across bootstrap, public staging and updates.

```bash
(
  set +x
  printf 'Session secret from password manager: ' >&2
  IFS= read -r -s STAGING_SESSION_SECRET </dev/tty
  printf '\nMFA sealing key from password manager: ' >&2
  IFS= read -r -s STAGING_MFA_KEY </dev/tty
  printf '\nBootstrap admin password from password manager: ' >&2
  IFS= read -r -s STAGING_SEED_PASSWORD </dev/tty
  printf '\nAPI-key client IPs or CIDRs, comma separated: ' >&2
  IFS= read -r STAGING_API_CIDRS </dev/tty
  printf '\n' >&2
  test "${#STAGING_SESSION_SECRET}" -ge 32
  test "${#STAGING_MFA_KEY}" -ge 32
  test "$STAGING_SESSION_SECRET" != "$STAGING_MFA_KEY"
  test "${#STAGING_SEED_PASSWORD}" -ge 12
  test -n "$STAGING_API_CIDRS"
  printf 'OCMS_SESSION_SECRET=%s\nOCMS_MFA_KEY=%s\nOCMS_SEED_ADMIN_PASSWORD=%s\nOCMS_API_ALLOWED_CIDRS=%s\n' \
    "$STAGING_SESSION_SECRET" "$STAGING_MFA_KEY" "$STAGING_SEED_PASSWORD" "$STAGING_API_CIDRS" |
    flyctl secrets import --stage --app "$STAGING_APP"
)
flyctl secrets list --app "$STAGING_APP"
```

At this point only those four secret names are expected. Later,
`OCMS_TRUSTED_PROXIES` is added after observing ingress. Do not place env-mode,
seeding, demo or MFA switches in secrets: they would override the TOML.

## 4. Bootstrap privately

This is the **only** deploy that uses the bootstrap profile. It creates the
initial admin on the attached volume with public routing absent.

```bash
flyctl deploy "$STAGING_CONTEXT" \
  --config "$STAGING_WORK/fly.staging.bootstrap.toml" \
  --app "$STAGING_APP" --ha=false --strategy rolling --remote-only \
  --build-arg "VERSION=mcp-staging-${STAGING_REV:0:12}" \
  --build-arg "GIT_COMMIT=$STAGING_REV" \
  --build-arg "BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)"

flyctl machines list --app "$STAGING_APP"
test "$(flyctl machines list --quiet --app "$STAGING_APP" | wc -w | tr -d '[:space:]')" -eq 1
flyctl volumes list --app "$STAGING_APP"
flyctl config show --app "$STAGING_APP" |
  jq -e '(.http_service == null) and ((.services // []) | length == 0)'
flyctl ssh console --app "$STAGING_APP" --command '/app/ocms -version'
flyctl image show --app "$STAGING_APP"
```

Confirm one Machine, one attached volume, no public services and the expected
commit in `-version`. Keep the exact image reference from the successful
deployment/image details for promotion; prefer its digest when available.
Enter the full reference, not an image from another app:

```bash
printf 'Bootstrap image reference from registry.fly.io/%s (tag or digest) ' "$STAGING_APP"
IFS= read -r STAGING_IMAGE
case "$STAGING_IMAGE" in
  "registry.fly.io/$STAGING_APP:"*|"registry.fly.io/$STAGING_APP@sha256:"*) ;;
  *) printf 'Expected an image in this staging app registry.\n' >&2; exit 1 ;;
esac
export STAGING_IMAGE
```

Open a **second terminal** and keep this tunnel running:

```bash
flyctl proxy 18081:8080 --app "$STAGING_APP" --bind-addr 127.0.0.1
```

Open `http://127.0.0.1:18081/login` in your browser. Complete these private
steps before enabling public routing:

1. Sign in as `admin@example.com` with the bootstrap admin password from
   section 3. Enroll the required authenticator and retain its recovery
   codes privately.
2. In **Users**, change the seeded admin's email and password to your own
   non-default credentials. Enter the acting admin's current password when
   requested. Sign out and verify the new login plus MFA; the bootstrap
   login must fail. Then remove the bootstrap password from Fly:
   `flyctl secrets unset OCMS_SEED_ADMIN_PASSWORD --stage --app "$STAGING_APP"`.
3. Enable **MCP Server** under **Modules**. OAuth remains disabled and draft authoring stays off in
   the bootstrap profile even after module activation.
4. Create a dedicated editor with a strong password; sign in as that editor
   in a separate browser session and enroll MFA. Add a small published test
   page and an ordinary draft, or import a reviewed content-only export.
   Use no production user/session/token database.
5. Prepare for the staging startup checks, which match production's. The
   development-mode first boot leaves **Developer**, **Embed** and
   **Migrator** active: deactivate them under **Modules** (or configure
   `OCMS_EMBED_PROXY_TOKEN` and the embed allowlists, or
   `OCMS_MIGRATOR_ALLOWED_DB_HOSTS`). Both Fly development profiles disable
   hCaptcha and the form CAPTCHA requirement. Keep hCaptcha credentials
   out of this app's settings and Fly secrets.

Both accounts and the MFA enrollment persist on the volume through promotion.
Finish this bootstrap before the next deploy. Close the tunnel with Ctrl-C
when you have finished; it is only a local connection.

If the owner defers the dedicated editor for the bounded R1.1 probe, record
that decision and the actual admin role in the acceptance matrix. The admin
must still have non-default credentials and MFA. Leave editor-role manual
coverage unverified; this exception does not authorize broader MCP scopes or
CMS writes.

## 5. Prepare Fly public ingress

Back in the first Bash session:

```bash
flyctl ips allocate-v4 --shared --app "$STAGING_APP"
flyctl ips allocate-v6 --app "$STAGING_APP"
flyctl ips list --app "$STAGING_APP"
```

Fly manages DNS and TLS for `$STAGING_HOST`. Do not add a custom
certificate for that hostname or change the `ocms.tech` zone. These address
allocation commands are for a new app; retain the existing addresses on later
deployments. Public routing begins when the public profile is deployed.

## 6. Promote the same image to public staging

The seeded credentials must already have been replaced. This changes the
runtime profile, not the tested image or database. It enables public HTTPS,
OAuth with MFA required and draft authoring off by default, demo/DCR/seeding off.
`OCMS_ENV=staging` gets the production hardening: the app refuses to start
with the documented default admin credentials, without
`OCMS_API_ALLOWED_CIDRS`, or without `OCMS_TRUSTED_PROXIES`. The trusted
proxies are only known after observing ingress (section 7), so this first
public deploy alone waives that one check with `--env`; the section 7 deploy
drops the waiver.

```bash
flyctl deploy "$STAGING_CONTEXT" \
  --config "$STAGING_WORK/fly.staging.toml" \
  --app "$STAGING_APP" --ha=false --strategy rolling --image "$STAGING_IMAGE" \
  --env OCMS_REQUIRE_TRUSTED_PROXIES=false

flyctl machines list --app "$STAGING_APP"
test "$(flyctl machines list --quiet --app "$STAGING_APP" | wc -w | tr -d '[:space:]')" -eq 1
flyctl volumes list --app "$STAGING_APP"
flyctl checks list --app "$STAGING_APP"
flyctl ssh console --app "$STAGING_APP" --command '/app/ocms -version'
```

Confirm the original volume remains attached, checks pass and the certificate
is trusted at the Fly hostname. Re-run health checks while provisioning
completes; never bypass certificate verification. Then:

```bash
curl --fail --silent --show-error "$STAGING_ORIGIN/health/live"
curl --fail --silent --show-error "$STAGING_ORIGIN/health/ready"
curl --fail --silent --show-error \
  "$STAGING_ORIGIN/.well-known/oauth-authorization-server" |
  jq -e --arg issuer "$STAGING_ORIGIN" \
    '.issuer == $issuer and .authorization_response_iss_parameter_supported == true'
curl --fail --silent --show-error \
  "$STAGING_ORIGIN/.well-known/oauth-protected-resource/api/mcp" |
  jq -e --arg resource "$STAGING_ORIGIN/api/mcp" --arg issuer "$STAGING_ORIGIN" \
    '.resource == $resource and .authorization_servers == [$issuer]'
curl --silent --show-error --dump-header - --output /dev/null \
  --request POST "$STAGING_ORIGIN/api/mcp" \
  --header 'Content-Type: application/json' \
  --header 'Accept: application/json, text/event-stream' --data '{}'
```

The last request must return 401 with `WWW-Authenticate` containing the HTTPS
`resource_metadata` URL. A 404 means MCP is inactive; stop and correct it.

## 7. Verify the Fly proxy and logs

Do this before connecting the real clients. The first probe intentionally has
no cookie, bearer token or OAuth query parameters. With proxy trust initially
unset, its access-log `from` field identifies the original peer:

```bash
STAGING_PROBE="peer-$(openssl rand -hex 8)"
export STAGING_PROBE
curl --fail --silent --show-error \
  "$STAGING_ORIGIN/health/live?staging_probe=$STAGING_PROBE"
flyctl logs --no-tail --app "$STAGING_APP" | rg --fixed-strings "$STAGING_PROBE"
flyctl ips list --app "$STAGING_APP"
```

Normal access logs show the resolved peer, not the raw forwarding headers.
Use that peer and Fly's documented forwarded chain to determine narrow
trusted peer/proxy addresses. The rightmost forwarded hop can be an app
public address; trusting only one observed peer is insufficient evidence.
oCMS currently reads `X-Forwarded-For`, not `Fly-Client-IP`. Do not guess a
global trust range. If the actual chain needs further inspection, collect only
the peer and IP headers on a controlled non-secret request before continuing;
do not enable general request/header logging. Enter the verified
addresses/CIDRs, comma separated:

```bash
printf 'Verified Fly peer/proxy IPs or CIDRs, comma separated: '
IFS= read -r STAGING_PROXY_CIDRS
test -n "$STAGING_PROXY_CIDRS"
printf 'OCMS_TRUSTED_PROXIES=%s\n' "$STAGING_PROXY_CIDRS" |
  flyctl secrets import --stage --app "$STAGING_APP"
flyctl deploy "$STAGING_CONTEXT" \
  --config "$STAGING_WORK/fly.staging.toml" \
  --app "$STAGING_APP" --ha=false --strategy rolling --image "$STAGING_IMAGE"

STAGING_PROBE="client-$(openssl rand -hex 8)"
export STAGING_PROBE
curl --fail --silent --show-error \
  "$STAGING_ORIGIN/health/live?staging_probe=$STAGING_PROBE"
flyctl logs --no-tail --app "$STAGING_APP" | rg --fixed-strings "$STAGING_PROBE"

STAGING_PROBE="spoof-$(openssl rand -hex 8)"
export STAGING_PROBE
curl --fail --silent --show-error \
  --header 'X-Forwarded-For: 203.0.113.77' \
  --header 'X-Real-IP: 203.0.113.77' \
  "$STAGING_ORIGIN/health/live?staging_probe=$STAGING_PROBE"
flyctl logs --no-tail --app "$STAGING_APP" | rg --fixed-strings "$STAGING_PROBE"
```

The access-log **resolved `from` field** must be your actual external client
IP, including for the spoofed request, and stay correct after redeployment.
It must not be the Fly peer or `203.0.113.77`. Sign in with MFA on the public
hostname and confirm the auth event has the same expected client IP. If the
observed Fly chain cannot be handled safely or the peer changes outside the
verified trust set, stop client acceptance and resolve that configuration or
middleware gap; do not widen trust to all addresses.

After a complete OAuth sign-in/token exchange and MCP call, inspect locally:

```bash
flyctl logs --no-tail --app "$STAGING_APP"
```

Record whether logs exclude raw code, state, verifier, access/refresh tokens
and article content; retain no secret values in the acceptance record. Keep
HTTP body/header debug logging off. This Fly check is separate from the
later nginx verification on the production host.

## 8. Run and record the client matrix

Use the expanded value of `$STAGING_ORIGIN/api/mcp`. For Claude Desktop, claude.ai,
ChatGPT web, Claude Code and Codex, record date, client/version, account tier,
OS/browser, commit/image, settings and actual GUI availability. CLI clients
also need their bearer-key mode checked: create expiring `mcp:access` keys
with appropriate per-key source CIDRs; add `mcp:drafts` for authorized draft authoring.
`pages:read` still needs the MCP drafts visibility setting.

R1.1 compatibility acceptance is complete, including its retired temporary
probe. For separately authorized R1.5 deployments, enable draft authoring in
Admin → MCP Server, grant only required scopes and follow
[desktop authoring acceptance](desktop-authoring.md). Test connect → fresh
sign-in/MFA → consent → context → owned draft save/read/update/translation
→ revoke → next request fails → reconnect. Use stable request IDs and current
revisions. Check anonymous preview denial; explicit sharing is available from
R1.6. The earlier R1.7 rollout at `df6e5d86` (2026-11-02) retained the
fragment/POST transport fix and legacy-link revocation migration introduced
by `31c55f8c9f67`. The earlier error-canary check
showed Fly Proxy recording a full legacy preview path before oCMS redaction;
the new transport keeps bearer credentials out of that request target.

On the `31c55f8c9f67` rollout, fresh Claude web and ChatGPT web links rendered
their pinned snapshots anonymously, including ChatGPT's tracking-query link.
Browser requests contained no bearer in URLs or referrers; redemption used a
fixed-endpoint POST body. Session previews stayed private. Revocation and controlled expiry
returned 404, and both new links are revoked. Eight real proxy errors and
all 247 captured app/proxy records contained neither test bearer. The proxy
records had empty URL fields; this does not prove proxy redaction. The error
probes replayed the observed targets with non-credential content because the
browser controller could not inject the Fly test header.

The `df6e5d86` rollout passed bounded Claude web/ChatGPT web context,
draft/translation, replay/conflict, pinned sharing and own-grant revocation
checks. Both clients reconnected with the dedicated Editor and shared MFA,
then read the existing drafts under exactly `mcp:access mcp:drafts`.
English/Russian account management, Editor denial from the admin overview,
manual/scheduled retention and owner-connection preservation were checked.
Both test shares and the temporary base grant were revoked. An exact-value
log-buffer check found neither test share bearer nor password; no new
upstream-error probe or full-release pass is claimed.

The subsequent native/CLI acceptance used the same `df6e5d86` binary, without
another deployment. Claude Code 2.1.316 and Codex 0.166.0 passed bounded draft
authoring in OAuth and bearer modes, revoked startup 401 denial and fresh
OAuth reconnect/readback. Both 90-minute, IPv4 `/32`-restricted keys were
deactivated. Native Desktop 4.4212.0 passed authoring, cross-client readback
and pinned sharing, but reconnect required Chrome web settings/shared-chat
consent; that run did not establish native-initiated reconnect. The dedicated
Editor and shared authenticator were used throughout, with exactly
`mcp:access mcp:drafts`; owner connections and older drafts were preserved.
Test shares and the temporary base grant are revoked. Six overlapping bounded
log slices showed no credential patterns; no new proxy-error experiment was
run.

For subsequent approved deployments, exclude concurrent old URL-issuing
writers, let startup migrate first, and repeat the fixed-path upstream-error
and real-client sharing checks. Keep HTTP body dumps disabled. Record actual
client, version, build and results in the acceptance record. Mark unavailable
capabilities as pending. The [current acceptance record](launch/r17-acceptance.md) covers
the later full EN/RU/DE draft demo, taxonomy/media, publication/lifecycle
tests and `16ac7161` alt-text verification. Its
[final ba044434 follow-up](launch/r17-acceptance.md#final-native-and-cli-verification--2026-11-04)
passed native-initiated Desktop reconnect, all four CLI OAuth/bearer paths
and scoped dependency revalidation. The later `be0e9cc3` rollout completes
staging content/translation review, with RU/DE current against EN 27/7.
The later owner-confirmed publication and final demo walkthrough are
complete. The normal editor publication check passed on `6c611040`.
DCR and unsupported authentication methods remain off. Do not reuse the
historical R1.1 probe result as a CMS-write pass.

## Subsequent source updates

Do not rerun first-install creation, seed/bootstrap or secret generation.
An app created before staging got the production startup checks needs,
before its next deploy: the `OCMS_API_ALLOWED_CIDRS` secret (section 3),
and the module preparation of section 4, step 5. Without
them the public profile refuses to start; check `flyctl logs` for the
`refusing to start` line naming the unmet check.
After the next separately approved commit, repeat section 1 to archive the
new reviewed source, then build/deploy the **public** profile:

```bash
flyctl deploy "$STAGING_CONTEXT" \
  --config "$STAGING_WORK/fly.staging.toml" \
  --app "$STAGING_APP" --ha=false --strategy rolling --remote-only \
  --build-arg "VERSION=mcp-staging-${STAGING_REV:0:12}" \
  --build-arg "GIT_COMMIT=$STAGING_REV" \
  --build-arg "BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
flyctl machines list --app "$STAGING_APP"
flyctl volumes list --app "$STAGING_APP"
flyctl checks list --app "$STAGING_APP"
flyctl ssh console --app "$STAGING_APP" --command '/app/ocms -version'
```

Repeat health, issuer, proxy and log verification. Redeploying must preserve
accounts, MFA, OAuth state, drafts, revisions, provenance and idempotency
records on the volume. The retired in-memory probe no longer exists. Retain the tested commit/image references for comparison and
recovery planning. Do not blindly roll an older binary back across a database
migration.

## Optional custom hostname later

Moving to `mcp-staging.ocms.tech` is a separate canonical-issuer change.
Review and test the new `OCMS_SITE_URL` in both profiles, attach the custom
hostname to this app, and use the actual DNS/verification records returned by
`flyctl certs setup`. Deploy only the public profile and reconnect clients to
the new issuer. Retain the existing secrets and volume. The original custom
hostname is deferred for R1.1; its DNS is outside the current deployment.

A configuration-only change may reuse an already reviewed image after
validating and recording the exact profile delta. It does not rebuild source
or authorize a Git commit/push. Source updates still use the clean commit
archive procedure above.

## Validation and scope

The prepared profiles are checked with Fly's strict config validator and
configuration tests. These commands were checked against installed Fly CLI
help and the official [configuration](https://docs.fly.io/reference/configuration),
[network services](https://docs.fly.io/networking/app-services),
[proxy tunnel](https://docs.fly.io/flyctl/proxy),
[staged secrets](https://docs.fly.io/flyctl/secrets-import) and
[deploy](https://docs.fly.io/flyctl/deploy) documentation.
App-name/region capacity, remote image builds, bootstrap on Fly, actual proxy
addresses, public TLS and real-client acceptance are verified
when the owner runs the procedure; preparation is not evidence of those passes.
