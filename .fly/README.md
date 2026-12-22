# oCMS Fly.io Deployment

This directory contains configuration and scripts for deploying oCMS to Fly.io.

## Prerequisites

1. [Fly.io CLI](https://fly.io/docs/hands-on/install-flyctl/) installed
2. Fly.io account (free tier is sufficient)
3. Git checkout and Docker with support for Linux AMD64 builds
4. `dig` and `curl`, which the deployment script uses to check the app's public addresses and homepage

## Quick Start

```bash
# 1. Login to Fly.io
fly auth login

# 2. Launch the app (first time only)
fly launch --no-deploy --copy-config

# 3. Create persistent volume for database
fly volumes create ocms_data --size 1 --region fra

# 4. Set required secrets
fly secrets set OCMS_SESSION_SECRET="$(openssl rand -base64 32)" --app ocms-demo

# 5. (Optional) Reduce memory usage for 256MB instances
fly secrets set GOGC=50 --app ocms-demo

# 6. Deploy
./.fly/scripts/deploy.sh

# 7. Open the app
fly open
```

The deployment script builds and deploys from the committed `HEAD` snapshot,
including its `fly.toml`. Commit intended demo changes before deploying.
Ignored site modules and other local edits stay outside the demo image. The
project Dockerfile generates `web/static/dist` from source during the build.

## Configuration

### Environment Variables

Set via `fly secrets set`:

| Variable | Required | Description |
|----------|----------|-------------|
| `OCMS_SESSION_SECRET` | Yes | Min 32 bytes for session encryption |
| `GOGC` | No | Set to `50` to reduce memory usage on 256MB instances |

Configured in `fly.toml`:

| Variable | Value | Description |
|----------|-------|-------------|
| `OCMS_HCAPTCHA_DISABLED` | `true` | Disable hCaptcha (no keys needed) |
| `OCMS_ENV` | `production` | Production mode |
| `OCMS_DO_SEED` | `true` | Enable demo seeding |
| `OCMS_DEMO_MODE` | `true` | Demo mode indicator |
| `OCMS_TRUSTED_PROXIES` | Fly proxy peer, app IPv6 and IPv4 | Resolve each visitor's own IP. The peer belongs to the current machine: verify it again if the machine is replaced (see `docs/demo-deployment.md`) |

### Volumes

The app uses a single 1GB volume mounted at `/app/data`:

- Database: `/app/data/ocms.db`
- Uploads: `/app/data/uploads/`
- Backups: `/app/data/backups/`

## Commands

### Deployment

```bash
# Deploy using script (recommended)
./.fly/scripts/deploy.sh

# Deploy and reset database (fresh seeding)
./.fly/scripts/deploy.sh --reset

# Check deployment status
fly status

# View logs
fly logs
```

Before building, the script checks that each A and AAAA address of
`ocms-demo.fly.dev` is listed in `OCMS_TRUSTED_PROXIES` exactly as `dig`
prints it. After deploying, it requests the public homepage up to 12 times,
five seconds apart (one to three minutes), and fails unless a request
completes with 200. It then sends one tagged request and fails unless the
Fly logs show, within 30 seconds, that the app resolved it to a public address outside
`OCMS_TRUSTED_PROXIES` (a private one means a stale proxy peer). On
failure it prints recent logs; the new release stays live. Fly's health
checks reach the machine from another address and do not notice a ban that
blocks visitors.

For a manual remote build, extract `git archive HEAD` into an empty directory
and run `fly deploy` there to use the committed source and Fly configuration.

### Monitoring

```bash
# Check app status
fly status

# View live logs
fly logs

# View recent logs
fly logs --no-tail

# Check health
curl https://ocms-demo.fly.dev/health
```

### SSH Access

```bash
# Interactive shell
fly ssh console

# Run single command
fly ssh console -C "ls -la /app/data"

# Check database size
fly ssh console -C "ls -lh /app/data/ocms.db"
```

### Demo Reset

To reset the demo to initial state (required after deploying new seeding features):

```bash
fly ssh console -C "/app/scripts/reset-demo.sh" -a ocms-demo
fly machines restart -a ocms-demo
```

> **Note:** Seeding only runs when data doesn't exist. To see new demo content (media, pages, etc.), reset the database.

### Scaling

```bash
# Scale memory (free tier max: 256MB)
fly scale memory 256

# Check current scale
fly scale show

# Restart machines
fly machines restart
```

## Architecture

```
┌─────────────────────────────────────────────────┐
│                   Fly.io                        │
│  ┌──────────────────────────────────────────┐  │
│  │         Fly Proxy (HTTPS/TLS)            │  │
│  └──────────────────┬───────────────────────┘  │
│                     │                           │
│  ┌──────────────────▼───────────────────────┐  │
│  │          oCMS Container                  │  │
│  │  ┌────────────────────────────────────┐  │  │
│  │  │    Go Binary (embedded assets)     │  │  │
│  │  │    - Admin UI                      │  │  │
│  │  │    - REST API                      │  │  │
│  │  │    - Theme rendering               │  │  │
│  │  └────────────────────────────────────┘  │  │
│  │                   │                       │  │
│  │  ┌────────────────▼────────────────────┐ │  │
│  │  │     Persistent Volume (/app/data)   │ │  │
│  │  │  - SQLite database                  │ │  │
│  │  │  - Uploaded media                   │ │  │
│  │  │  - Backups                          │ │  │
│  │  └─────────────────────────────────────┘ │  │
│  └──────────────────────────────────────────┘  │
└─────────────────────────────────────────────────┘
```

## Default Credentials

When the demo starts fresh:

| Role | Email | Password |
|------|-------|----------|
| Admin | `admin@example.com` | `changeme1234` |

> **Note:** This is a public demo. Data may be reset at any time.

For demo with additional users, set `OCMS_SEED_DEMO_USERS=true`.

## Troubleshooting

### App not starting

```bash
# Check logs for errors
fly logs

# Check machine status
fly machines list

# Force restart
fly machines restart
```

### No started VMs (SSH fails)

If you see `Error: app ocms-demo has no started VMs`:

```bash
# Start machines first
fly machines start -a ocms-demo

# Or trigger start via HTTP request
curl https://ocms-demo.fly.dev/health

# Then run your SSH command
fly ssh console -C "your-command" -a ocms-demo
```

> **Note:** With `auto_stop_machines = 'stop'`, VMs stop when idle. They auto-start on HTTP requests but must be manually started for SSH access.

### Database issues

```bash
# Check database exists
fly ssh console -C "ls -la /app/data/"

# View database size
fly ssh console -C "du -h /app/data/ocms.db"
```

To check the database's integrity, download a copy and check it on your own
computer, which needs `sqlite3`. The image does not include it, and a running
site's database must not be opened with it anyway. The `-wal` file holds
recent changes, so download both files:

```bash
COPY_DIR=$(mktemp -d)
fly ssh sftp get /app/data/ocms.db "$COPY_DIR/ocms.db" -a ocms-demo
fly ssh sftp get /app/data/ocms.db-wal "$COPY_DIR/ocms.db-wal" -a ocms-demo
sqlite3 "$COPY_DIR/ocms.db" "PRAGMA integrity_check;"

# Delete the copy afterwards: it holds accounts and visitor data
rm -rf -- "$COPY_DIR"
```

A healthy database prints `ok`. If the check reports errors, download a fresh
copy and check again: the site may have written to the database between the two
downloads.

### Volume issues

```bash
# List volumes
fly volumes list

# Check volume attachment
fly machines list --json | jq '.[].config.mounts'
```

### Health check failures

```bash
# Test health endpoints
curl -v https://ocms-demo.fly.dev/health/live
curl -v https://ocms-demo.fly.dev/health/ready

# Check internal health
fly ssh console -C "wget -qO- http://localhost:8080/health"
```

## Cost

Using Fly.io free tier:

| Resource | Usage | Free Tier Limit |
|----------|-------|-----------------|
| VM | shared-cpu-1x, 256MB | 3 VMs |
| Volume | 1GB | 3GB total |
| Bandwidth | ~10-50GB/month | 160GB/month |

**Estimated cost: $0/month** (within free tier limits)

## Files

```
.fly/
├── README.md           # This file
└── scripts/
    ├── deploy.sh       # Build and deploy script
    └── reset-demo.sh   # Demo reset script

fly.toml                # Fly.io configuration (project root)
```
