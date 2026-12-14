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

### Prerequisites

1. [Fly.io CLI](https://fly.io/docs/hands-on/install-flyctl/) installed
2. Fly.io account (free tier is sufficient)
3. Git checkout and Docker with support for Linux AMD64 builds
4. `dig` and `curl`, which the deployment script uses to check the app's public addresses and homepage

### Quick Start

```bash
# Login to Fly.io
fly auth login

# Launch the app (first time only)
fly launch --no-deploy --copy-config

# Create persistent volume for database
fly volumes create ocms_data --size 1 --region fra

# Set required secrets
fly secrets set OCMS_SESSION_SECRET="$(openssl rand -base64 32)" --app ocms-demo

# Deploy
./.fly/scripts/deploy.sh
```

The deployment script uses the source and Fly configuration from committed
`HEAD`. Commit intended demo changes before deploying. The image build
generates `web/static/dist` from that source and excludes local site modules.

### Configuration

The `fly.toml` in the project root configures:

- **Region**: `fra` (Frankfurt, customizable)
- **Stop timeout**: `kill_timeout = 60`, so the app can drain requests (up to 30 seconds) and shut down before Fly stops it
- **VM**: shared-cpu-1x, 256MB RAM
- **Volume**: 1GB persistent storage at `/app/data`
- **Health checks**: Liveness (`/health/live`) and readiness (`/health/ready`)
- **Auto-scaling**: Stops when idle, auto-starts on HTTP requests

Environment variables are set in `fly.toml` under `[env]` (excerpt):

```toml
[env]
  OCMS_ENV = 'production'
  OCMS_DO_SEED = 'true'
  OCMS_DEMO_MODE = 'true'
  OCMS_DB_PATH = '/app/data/ocms.db'
  OCMS_UPLOADS_DIR = '/app/data/uploads'
```

The file also sets `OCMS_ACTIVE_THEME` (`developer`), `OCMS_SITE_URL`, and switches off the production `OCMS_REQUIRE_*` checks that need configuration the demo does not have (API CIDRs, form captcha and so on). It sets `OCMS_MIGRATOR_ALLOWED_DB_HOSTS` to the unresolvable `db.invalid` to satisfy the Migrator startup audit.

`OCMS_TRUSTED_PROXIES` lists Fly's proxy peer for the current demo machine and the app's own public addresses, so each visitor resolves to their own IP and the production trusted-proxy check stays on. Without it every visitor shares the proxy's address: on 6 December 2026 a single Sentinel auto-ban on that address locked the whole demo out.

- If the machine is replaced, its proxy peer changes. Find the new one with the first probe of section 7 in [MCP staging on Fly](mcp-staging-fly.md), run against `ocms-demo`, and update `fly.toml`. Until then the demo stays up, because Sentinel never auto-bans private addresses, but every visitor shares one address: rate limits and login lockout count them together, auto-bans stop, and oCMS logs a warning naming the untrusted proxy (masked in demo mode). The `deploy.sh` attribution check fails in that state.
- If the app's public addresses change (`fly ips`), the visitors arriving on an unlisted one could be locked out again, because it is public. `deploy.sh` therefore refuses to deploy while `ocms-demo.fly.dev` resolves to an address the list lacks.

Secrets (set via `fly secrets set`):

| Variable | Required | Description |
|----------|----------|-------------|
| `OCMS_SESSION_SECRET` | Yes | Min 32 bytes; keys CSRF protection (sessions are stored server-side) |

### Deployment Scripts

```bash
# Standard deployment
./.fly/scripts/deploy.sh

# Deploy with database reset (re-seeds fresh content)
./.fly/scripts/deploy.sh --reset
```

Before building, the script looks up the A and AAAA records of `ocms-demo.fly.dev` separately and checks that each address is listed in `OCMS_TRUSTED_PROXIES` exactly as `dig` prints it; a failed lookup or a missing family stops the deploy. After deploying, it requests the public homepage up to 12 times, five seconds apart (one to three minutes), and fails unless a request completes with 200. It then sends one tagged request, waits up to 30 seconds for the client address the app resolved for it to appear in the Fly logs, and fails unless that is a public address outside `OCMS_TRUSTED_PROXIES`: a private one means the proxy peer in the list is stale. A missing record or unreadable logs fail the check too. On failure it prints recent logs; the new release stays live. Fly's own health checks reach the machine from another address, so they do not notice a ban that blocks visitors.

### Demo Reset

In demo mode the application resets itself: the `demo_reset` scheduler job runs daily at 01:00 UTC, deleting the database and uploads and sending SIGTERM so the machine restarts and re-seeds, and a startup check runs the same reset when more than 24 hours have passed since the last one.

To reset the demo to its initial state by hand:

```bash
# Option 1: Run reset script
fly ssh console -C "/app/scripts/reset-demo.sh"
fly machines restart -a ocms-demo

# Option 2: Delete database and restart
fly ssh console -C "rm /app/data/ocms.db*" -a ocms-demo
fly machines restart -a ocms-demo
```

### Monitoring

```bash
# View live logs
fly logs

# Check health
curl https://ocms-demo.fly.dev/health

# SSH into the container
fly ssh console
```

### Cost

Using Fly.io free tier:

| Resource | Usage | Free Tier Limit |
|----------|-------|-----------------|
| VM | shared-cpu-1x, 256MB | 3 VMs |
| Volume | 1GB | 3GB total |
| Bandwidth | ~10-50GB/month | 160GB/month |

## Docker

The project includes a multi-stage `Dockerfile` that:

1. Builds the Go binary with embedded assets
2. Creates a minimal Alpine-based runtime image
3. Includes the demo reset script at `/app/scripts/reset-demo.sh`

Build and run locally:

```bash
git archive HEAD | docker build -t ocms-demo -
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

fly.toml                 # Fly.io configuration
Dockerfile               # Multi-stage Docker build
internal/store/
  seed_demo.go           # Demo content seeding logic
```
