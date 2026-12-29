# Demo Mode & Fly.io Deployment

This guide covers oCMS demo mode for showcasing features, and deploying to Fly.io as a public demo instance.

## Demo Mode

Demo mode seeds sample content (users, pages, categories, tags, media, menus and a sample form) when the application starts. It's designed for public demos and evaluations.

### Enabling Demo Mode

Both environment variables are required (demo seeding is gated on `OCMS_DO_SEED`):

```bash
OCMS_DO_SEED=true        # Required: enable base seeding (admin user, config, menus)
OCMS_DEMO_MODE=true      # Enable demo content seeding (requires DO_SEED=true)
```

### Demo Content

When enabled, `SeedDemo` creates:

| Content | Count | Details |
|---------|-------|---------|
| Users | 2 | Admin and editor with demo credentials |
| Categories | 4 | Blog, Portfolio, Services, Resources |
| Tags | 7 | Tutorial, News, Featured, Go, Web Development, Design, Open Source |
| Pages | 11 | Ten published pages and posts, plus an unpublished editorial draft |
| Media | 10 | Editorial photographs with thumbnails and responsive variants |
| Forms | 1 | A contact form with fields to inspect in the form builder |
| Menu items | 7 | Home, Blog, Portfolio, Services, About, Contact, Cookie Policy |

### Demo Credentials

| Role | Email | Password |
|------|-------|----------|
| Admin | `demo@example.com` | Follow the back-office link in the demo banner. On the sign-in page, choose **Fill demo credentials**, then **Login**. |
| Editor | `editor@example.com` | `demo1234demo` |
| Default admin | `admin@example.com` | Seeded with `changeme1234`, but rotated to a random password at startup in demo mode, so it cannot be used |

### Demo sessions

Fly can stop the demo when it is idle. On the next visit, the server reads its existing database from the volume and generates a new public demo admin password. An existing signed-in browser can continue its tour. A new sign-in uses the latest password.

Sessions expire after two hours without a request or 24 hours after sign-in. The daily [demo reset](#demo-reset) also ends all sessions and replaces sample content and uploads. After that reset, use **Fill demo credentials** and sign in again.

### Demo Mode Restrictions

In demo mode, certain actions are restricted to prevent abuse while still allowing visitors to explore the admin interface:

| Area | Allowed | Blocked |
|------|---------|---------|
| Pages and posts | Browse published pages and create or edit drafts in the admin editor | Change a published page, schedule, publish, unpublish or delete |
| Tags, categories, menus, media, forms, widgets | View | Create, edit, delete |
| Themes | View, switch active theme | Edit theme settings (colors, options), import, delete |
| Users | View | Create, edit, delete, change roles |
| Site config | View | Edit |
| Languages | View | Edit |
| API keys, webhooks | View | Create, edit, delete |
| Import/export | View options and descriptions | Upload, validate, import or download data |
| Modules | View | Toggle, change settings |
| Cache | View stats | Clear cache |
| Scheduler | View jobs | Edit schedules, reset, trigger, custom-task actions |
| Media uploads | — | All uploads blocked |
| DB Manager module | — | SQL execution |
| Form submissions | View | CSV export |
| Two-factor authentication | View status | Set up, replace, turn off, reset (off in demo mode: the demo accounts are shared, so `OCMS_REQUIRE_MFA` is ignored) |

### Idempotent Seeding

Demo seeding is idempotent - running it multiple times won't create duplicates. Each seed function checks for existing data before creating new records.

To re-seed with updated content, delete the database first:

```bash
rm ./data/ocms.db*
```

### Uploads Directory

Demo media files are stored in the uploads directory. Configure with:

```bash
OCMS_UPLOADS_DIR=./uploads    # Default
OCMS_UPLOADS_DIR=/app/data/uploads  # Example for containerized deployments
```

## Fly.io Deployment

### Choose the demo profile

Use this profile only for a disposable public demo. It seeds shared accounts,
relaxes production checks and periodically erases demo data. For a private
first boot and an OAuth staging environment, follow [MCP staging](mcp-staging-fly.md).

Install Bash, Git, [flyctl](https://fly.io/docs/hands-on/install-flyctl/),
`jq`, `dig`, `curl` and Docker with Linux AMD64 support. The demo script uses
the `fly` command. Run the following commands from the core checkout.

| File in core | Private file | Purpose |
| --- | --- | --- |
| [fly.toml.example](../fly.toml.example) | `fly.toml` | Public demo |
| [fly.staging.bootstrap.toml.example](../fly.staging.bootstrap.toml.example) | `fly.staging.bootstrap.toml` | Staging first boot |
| [fly.staging.toml.example](../fly.staging.toml.example) | `fly.staging.toml` | Staging updates |

The default profile directory is `ocms-deploy-private` beside the core checkout.
Set `OCMS_FLY_CONFIG_DIR` to an absolute directory to use another location.
Back up this directory privately. Keep credentials in [Fly secrets](https://fly.io/docs/apps/secrets/).

For an existing demo, keep the private profile with the latest verified proxy
settings. When migrating an older checkout, save the working copy there before
updating core. For a fresh installation, copy the example once.

```bash
export OCMS_FLY_CONFIG_DIR="${OCMS_FLY_CONFIG_DIR:-$(cd .. && pwd)/ocms-deploy-private}"
mkdir -p -m 700 "$OCMS_FLY_CONFIG_DIR"
DEMO_CONFIG="$OCMS_FLY_CONFIG_DIR/fly.toml"
(umask 077 && set -C && cat fly.toml.example > "$DEMO_CONFIG")
```

Edit that copy. Choose a unique app name, set `OCMS_SITE_URL` to
`https://<app>.fly.dev`, and select a region and volume name. Replace the
example proxy addresses with the verified addresses for your app. The
sample uses 256 MB RAM, one shared CPU and one volume at `/app/data`.
Keep the 60-second shutdown timeout so oCMS can drain active requests.

### First installation

Skip resource creation and secret generation for existing apps. For a new
app, sign in to Fly and check the organization before creating resources.
Read the target from the edited profile.

```bash
DEMO_CONFIG="${OCMS_FLY_CONFIG_DIR:-../ocms-deploy-private}/fly.toml"
DEMO_APP=$(fly config show --local --config "$DEMO_CONFIG" | jq -er '.app')
DEMO_REGION=$(fly config show --local --config "$DEMO_CONFIG" | jq -er '.primary_region')
DEMO_VOLUME=$(fly config show --local --config "$DEMO_CONFIG" | jq -er '.mounts[0].source')
```

```bash
set -euo pipefail
test -n "$DEMO_APP" && test "$DEMO_APP" != example-ocms-demo || exit 1
fly apps create "$DEMO_APP"
fly volumes create "$DEMO_VOLUME" --size 1 --count 1 --region "$DEMO_REGION" --app "$DEMO_APP"
fly ips allocate-v4 --shared --app "$DEMO_APP"
fly ips allocate-v6 --app "$DEMO_APP"
fly ips list --app "$DEMO_APP"
printf 'OCMS_SESSION_SECRET=%s\n' "$(openssl rand -hex 32)" | fly secrets import --stage --app "$DEMO_APP"
```

### Verify proxy addresses

Use the exact A and AAAA addresses for `$DEMO_APP.fly.dev` in
`OCMS_TRUSTED_PROXIES`. Include the verified private Fly proxy peer as a
single address. For a new Machine whose peer is unknown, start with the two
public addresses. The first deployment can then report a private address
in the visitor check. The release stays live. Confirm the peer using the
tagged request in [section 7](mcp-staging-fly.md#7-verify-the-fly-proxy-and-logs)
with the demo app and origin, then update the private file and redeploy.
Never trust an entire private network to accommodate changes.

A stale peer makes visitors share rate limits and login lockouts. Repeat the
check after Machine or network changes. The script checks DNS before
building. After deployment it requests the homepage and checks a unique
request in Fly logs. A complete HTTP 200 response and a public visitor
address outside the trusted list are required for success.

### Deploy and monitor

```bash
./.fly/scripts/deploy.sh --check
./.fly/scripts/deploy.sh
./.fly/scripts/deploy.sh --status
```

`--check` validates the selected profile and DNS without deploying.
`--status` reports the selected app and its health checks. Each runs alone.
The normal deployment builds from committed `HEAD`, excluding local modules
and live Fly profiles even on older revisions. It snapshots the private
profile outside the Docker context and passes that file and its app name to
Fly explicitly. Profile changes take effect on the next deployment without
a core commit. Use `--logs` to inspect recent logs after deployment.

### Demo reset

The daily reset runs at 01:00 UTC. Startup also resets a demo that has gone
more than 24 hours without a reset. To deliberately erase the demo database
and uploads after deploying, use `./.fly/scripts/deploy.sh --reset`. The next
start seeds fresh demo content. Leave this option off during routine updates.

## Docker

The project includes a multi-stage `Dockerfile` that:

1. Builds the Go binary with embedded assets
2. Creates a minimal Alpine-based runtime image
3. Includes the demo reset script at `/app/scripts/reset-demo.sh`

Build and run locally:

```bash
git archive HEAD -- . ':(exclude)fly*.toml' | docker build -t ocms-demo -
# --stop-timeout 60 lets the app drain requests (up to 30 seconds) and shut down on docker stop
# The image defaults to OCMS_ENV=production, which refuses to start without
# OCMS_TRUSTED_PROXIES and OCMS_API_ALLOWED_CIDRS; use development for a local try-out
docker run -p 8080:8080 --stop-timeout 60 \
  -e OCMS_SESSION_SECRET="$(openssl rand -base64 32)" \
  -e OCMS_ENV=development \
  -e OCMS_DO_SEED=true \
  -e OCMS_DEMO_MODE=true \
  -v ocms_data:/app/data \
  ocms-demo
```

## Files

```
.fly/
  README.md              # Detailed Fly.io deployment guide
  scripts/
    deploy.sh            # Build and deploy script
    reset-demo.sh        # Demo reset script
    prepare-staging.sh   # Validate staging profiles and prepare source

fly.toml.example         # Public demo template
Dockerfile               # Multi-stage Docker build
internal/store/
  seed_demo.go           # Demo content seeding logic
```
