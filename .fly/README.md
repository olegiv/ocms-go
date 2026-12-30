# Fly.io operations

Copy [fly.toml.example](../fly.toml.example) to a private directory as
`fly.toml`. The script looks in `../ocms-deploy-private` beside core by
default. Set `OCMS_FLY_CONFIG_DIR` to use another directory. Keep
credentials in Fly secrets.

## Public repository checks

Keep instance profiles, deployment scripts and operational records in a
private repository. Use placeholders in public examples. Before committing,
initialize the pinned wiki with `git submodule update --init wiki` and
run `go run ./scripts/check-privacy -staged` from the core root. A missing
wiki or unavailable pin stops the check. Supply `-wiki PATH` to use a
different local copy or bare repository.

The repository pre-commit hook checks the index. Commit preparation also
checks the exact candidate snapshot before building or drafting. Pre-push
checks outgoing revisions. A new branch needs a local tracking reference
for that remote's master or default branch. Preserve any existing review
hooks when enabling these hooks. CI checks the full tree, incoming commits
and pinned wiki revisions after Git receives the push. Independent wiki
edits enter this check when core references them.

The check covers text including UTF-16, deployment profiles, hosts, IPs
and common credential assignments. Keep the address table limited to
reviewed example and policy literals in the named files. Binary assets
are outside the check. Review the diff before pushing.

## Public demo

Follow the [setup and migration guide](../docs/demo-deployment.md#flyio-deployment)
for prerequisites, first installation, secrets and proxy verification.
For an existing demo, run the checks from the core checkout.

```bash
./.fly/scripts/deploy.sh --check
./.fly/scripts/deploy.sh --status
```

The first command validates the profile, prepares the committed source and
checks both DNS families. The second reads status and health from Fly.
Neither command changes the app.

To deploy the reviewed commit with the private demo configuration, run

```bash
./.fly/scripts/deploy.sh
```

The script snapshots the profile outside the build context. It builds from
`git archive HEAD` and passes the same verified profile to `fly deploy` with
explicit `--config` and `--app`. Check the target before deploying. A changed
private profile takes effect without a core commit. `--logs` adds recent logs.
`--reset` deletes the demo database and uploads after deployment and restarts
the Machine. Use it only for a deliberate reset.

When the client address check fails, the new release may already be live.
Check the [proxy instructions](../docs/demo-deployment.md#verify-proxy-addresses)
and fix the private file before retrying. Check the actual visitor path even
when both Fly health checks pass.

## Monitor the demo

Use the app name from the private profile for every command. Check the
displayed value before running administrative commands.

```bash
DEMO_CONFIG="${OCMS_FLY_CONFIG_DIR:-../ocms-deploy-private}/fly.toml"
DEMO_APP=$(fly config show --local --config "$DEMO_CONFIG" | jq -er '.app')
printf 'Demo target %s\n' "$DEMO_APP"
fly status --app "$DEMO_APP"
fly logs --no-tail --app "$DEMO_APP"
fly checks list --app "$DEMO_APP"
curl -fsS "https://$DEMO_APP.fly.dev/health"
```

The demo may stop when idle. A request to its public URL starts the Machine
again. Check its status before using SSH.

### Database issues

```bash
# Check database exists
fly ssh console --app "$DEMO_APP" -C "ls -la /app/data/"

# View database size
fly ssh console --app "$DEMO_APP" -C "du -h /app/data/ocms.db"
```

To check the database's integrity, download a copy and check it on your own
computer, which needs `sqlite3`. The image does not include it, and a running
site's database must not be opened with it anyway. The `-wal` file holds
recent changes, so download both files:

```bash
COPY_DIR=$(mktemp -d)
fly ssh sftp get /app/data/ocms.db "$COPY_DIR/ocms.db" --app "$DEMO_APP"
fly ssh sftp get /app/data/ocms.db-wal "$COPY_DIR/ocms.db-wal" --app "$DEMO_APP"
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
fly volumes list --app "$DEMO_APP"

# Check volume attachment
fly machines list --app "$DEMO_APP" --json | jq '.[].config.mounts'
```

### Health check failures

```bash
# Test health endpoints
curl -v "https://$DEMO_APP.fly.dev/health/live"
curl -v "https://$DEMO_APP.fly.dev/health/ready"

# Check internal health
fly ssh console --app "$DEMO_APP" -C "wget -qO- http://localhost:8080/health"
```
