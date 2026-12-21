# Deploying oCMS with ocmsctl

`ocmsctl` deploys and operates oCMS sites on a Linux server with one systemd
unit per site (`ocms@<site>`) and Nginx (Plesk) in front. A unit can follow the
shared binary or have a core-managed site release track.

It is one Go program (`cmd/ocmsctl`) used in two places:

- **on your machine** it builds, uploads and calls the server over `ssh`;
- **on the server** it installs releases, restarts sites behind a health check,
  provisions sites, backs them up and monitors them.

Deployment decisions run in Go on both ends. Initial bootstrap uses one fixed
installer line over SSH to install the server tool. Your `~/.ssh/config`, agent and jump hosts apply, because the system
`ssh` and `rsync` are used.

## What a deploy does

`ocmsctl deploy <host> <site>...`

1. Builds the Linux binary (`make build-linux-amd64`). From a site repository
   that is the site Makefile, so the binary carries the site's custom modules.
2. Computes its SHA-256 and streams it to the server over ssh.
3. The server verifies the digest and that the file is a Linux executable.
   A bad upload stops here: nothing was installed, nothing was stopped.
4. Keeps a snapshot of each named site's database in
   `/opt/ocms/site-releases/<site>/backups/` (root's, 0700; the newest three
   per site). A site with no database yet has none; a snapshot that fails stops
   the deploy here.
5. Installs it as a new release, `/opt/ocms/releases/<time>-<digest>/ocms`, and
   switches the `/opt/ocms/bin/ocms` symlink to it by rename. Running sites keep
   the binary they started from.
6. Stops the named sites, starts them (systemd gives each up to 60 seconds to
   drain requests), and waits for each to answer `/health` (30 seconds; change
   with `--health-timeout 1m`).
7. Asks every healthy site once more after 3 seconds. systemd restarts a binary
   that exits, so a site that dies right after its first answer would otherwise
   pass.
8. Reports each site `OK` or `FAILED` with the last lines of its log, and exits 1
   if any failed. A site that did not stop is not started (its old process may
   still hold the port); the other sites carry on. If the ssh connection drops,
   the server's ocmsctl carries on to the end.

There is no automatic rollback: the new binary may already have migrated a
database. The failed release stays installed, and the output names the
snapshots taken before it and, when it can check the release before, the
command that goes back (`ocmsctl rollback`).

Sites you do not name keep running the old binary until they restart.
After a deployment passes its health checks, the last 3 releases are kept.
Failed deployments and installs without restart targets do not prune releases,
so retries preserve the last working binary.

## Layout on the server

```
/opt/ocms/bin/ocms -> ../releases/<release>/ocms    current release (symlink)
/opt/ocms/bin/ocmsctl                               this tool
/opt/ocms/releases/<release>/ocms                   retained releases
/opt/ocms/policy.json                               modules the shared file must carry,
                                                    per site on it (see layouts)
/opt/ocms/site-releases/<site>/                     a site's own track (site pin) and,
                                                    for every site, backups/: database
                                                    snapshots from before each release
/opt/ocms/pre-migration/                            what `migrate` replaced (root's alone)
/etc/ocms/sites.conf                                site registry: ID DIR USER PORT
/etc/ocms/alert                                     optional alert hook
/etc/systemd/system/ocms@.service                   unit template
/etc/systemd/system/ocms@<site>.service.d/instance.conf   per-site user and directory
/etc/systemd/system/ocms@<site>.service.d/zzzzzzzzzz-managed-log.conf   unit output, no environment file
/etc/cron.d/ocms                                    nightly backup, health check every 5 min
/etc/logrotate.d/ocms                               generated from the registry
/var/log/ocms/<site>/ocms.log                       application log (site user, 0640)

/var/www/vhosts/<domain>/ocms/                      one site
├── .env                 configuration and secrets (0600)
├── data/ocms.db         SQLite database
├── uploads/             media
├── custom/themes/       custom themes (core themes are in the binary)
├── logs/error.log       errors only
└── backups/             backups (0700)
```

The application log is outside the site's directory on purpose. systemd opens
a unit's output file as root, before the site user takes over. In a directory
the site user can write to, that user could replace the file with a link and
have root write to any file on the server. `/var/log/ocms` and each site's
directory in it are root's alone; ocmsctl creates the log owned by the site
user, so `ocmsctl logs` and the site user can still read it.

For the same reason systemd reads no `.env`. An `EnvironmentFile=` is read
as root at each start, and a link the site user put in place of `.env`
would hand that site another site's secrets, or any root-only file of
`KEY=VALUE` lines. oCMS reads `.env` from its working directory itself, as
the site user, so such a link fails on the file's own permissions. The
managed drop-in resets `EnvironmentFile=` for units set up with one.

systemd and oCMS parse a `.env` differently, and oCMS keeps what systemd
sets. So before a unit set up with one is converted (`migrate`, `layout`,
`site pin`, `site share`, `site log`, each before it changes anything),
ocmsctl reads its `.env` as the site user and requires every line to be in
a form both read alike:

- a blank line, or a comment with `#` in the first column, in printable
  ASCII without a backslash
- `OCMS_NAME=value`: only oCMS's own variables, no space around `=`, each
  set once, and not `OCMS_ENV_FILE`; the value plain (letters, digits and
  `_.,:/+=@%~?&*!^()[]{}|<>;-`), or in single quotes without `'` or `\`, or
  in double quotes without `"`, `\`, `$` or a backtick
- nothing else: no carriage return, NUL or other control character, and no
  text beyond ASCII, even in a comment

`.env` must be the file itself, not a link (the check runs outside the
unit's sandbox, and the unit has its own `/tmp`), and at most 1 MiB; a
larger `.env` also stops the site's backups. Other variables (`TZ`,
`GOMEMLIMIT`, ...) belong in the unit, as `Environment=` in a drop-in. The
unit must run in the site's directory; its `Environment=` and the service
manager's environment must name no `OCMS_` variable, and it must set no
`PassEnvironment=` or `UnsetEnvironment=`. While the site runs, ocmsctl
also compares `.env` with the process's environment, both ways (a `.env`
changed since the last start needs a restart first), and checks that the
site sees the same `.env` file as the server: a mount in the unit, such as
`BindPaths=`, could show it another, which oCMS would read. No refusal
shows a value. Problems in `.env` are named by line number (a file oCMS
cannot parse at all gets one general error); only the comparison with the
running process names variables: those of a file that passed whole (until
then, a name-shaped part of a line may belong to a value), and those the
process has that `.env` does not set. A stopped site is checked, not
compared, and says so. Neither a mount the unit gained since its process
started nor a mount source replaced since then is checked: the site sees
those only from its next start. To clear a mount refusal, remove the mount
from the unit, reload systemd and restart the site. A running site whose
directory is reached through an absolute symbolic link is refused, even
when both views hold the same file.

The checks see each unit as systemd has it loaded. Every conversion reloads
systemd first, under the deployment lock, so an edit to a unit still waiting
for a reload is checked as well; if a per-site check refuses `site log`,
systemd has already reloaded. `migrate --plan` and `layout --plan` do
not reload: they check what systemd has loaded. `site log` needs at least
one site, named or from the registry with `--all`, and checks every site
before it converts any; a log directory someone besides root could change
is found only when a site's conversion reaches it. A managed log drop-in
that is not a plain file is refused: by `site log` before anything
changes, by the other conversions when they reach it. If the conversion's
reload fails, or once the managed drop-in is loaded systemd would still
read an environment file (a drop-in sorting after it names one), ocmsctl
puts that drop-in back as it was (removed, or an older version's file with
its permissions), reloads systemd and refuses. If putting it back or that
reload fails too, it says so: check the drop-in, then run
`systemctl daemon-reload`. Nothing else is undone: the site's log file
stays (created, its owner and mode set), and so does what the command did
before (`site pin` and `layout` may have installed a release drop-in,
`site share` removed one, `migrate` archived launch overrides, `site add`
written the unit's drop-in); in a command over several sites, others may
have converted. If writing the log rotation fails, the conversion has taken
effect. The checks hold when they run: an edit root makes to a unit while
a conversion runs is not covered.

A server an older ocmsctl set up keeps systemd reading `.env` until each
site is converted: run `ocmsctl site log --all` once after updating
ocmsctl. Until then `start`, `restart`, a themes-only deploy and the
monitor's restarts still have systemd read it; deploys and rollbacks refuse
such a site, and so does a layout that restarts it or leaves it alone (one
it moves without a restart is converted, if it passes the checks above). If
a conversion stops part-way, correct what it names and run it again.

These are the defaults. A site's `.env` may move its database
(`OCMS_DB_PATH`), uploads (`OCMS_UPLOADS_DIR`), custom files
(`OCMS_CUSTOM_DIR`, themes in its `themes/`) and error log
(`OCMS_ERROR_LOG_PATH`); backups, `pull`, themes and `logs --errors` follow
it. ocmsctl reads that file as the site user, never as root.

Each site listens on its own loopback port (8081, 8082, ...).

## First-time server setup

From a checkout of oCMS, with root ssh access to the server (without a
checkout, see [From a release download](#from-a-release-download)):

```bash
make server-setup HOST=root@server.example.com
```

This builds `ocmsctl`, installs it as `/opt/ocms/bin/ocmsctl` and runs
`ocmsctl init` on the server. On a server the shell scripts set up, `init`
refuses while their cron scripts are in place: use
[`make server-migrate`](#moving-from-the-shell-scripts) instead. It installs the systemd unit template and
generates the logrotate configuration. It creates the site registry and cron
file if they are missing. It keeps a cron file that is there, but refuses one
without an active line that runs `/opt/ocms/bin/ocmsctl backup` as root and
one that runs `/opt/ocms/bin/ocmsctl check` (the full path: a bare `ocmsctl`
through `PATH` does not count), before it changes anything else; the new
`ocmsctl` is installed by then. Run it again to update `ocmsctl` on the server
after updating oCMS. Without a registry, commands for every site (`--all`, and `status`,
`backup` and `check` without site names) fail instead of finding no sites.

For an ARM server add `SERVER_ARCH=arm64` to this and the other `make` commands.

On a fresh server, install the CMS binary while the site registry is still
empty. Build the frontend assets first:

```bash
make assets
make deploy HOST=root@server.example.com SITES=--all RELEASE=local
```

With an empty registry this installs `/opt/ocms/bin/ocms` without starting any units.

### From a release download

Release archives from v0.34.0 hold `ocms` and `ocmsctl` for their platform,
so a server can be set up and deployed without a checkout. That takes two
archives from the same release: one for your workstation (Linux, or macOS on
Apple silicon; there is none for Intel Macs or Windows) and one for the
server's architecture (`uname -m`: `x86_64` is `linux-amd64`, `aarch64` is
`linux-arm64`). Download them with `curl` or `gh release download` (a
browser marks them for macOS Gatekeeper), verify each, and extract each into
a new directory. The block stops at the first failure:

```bash
v=v0.34.0
(
  set -eu
  for a in ocms-darwin-arm64 ocms-linux-amd64; do
    curl -fLO "https://github.com/olegiv/ocms-go/releases/download/$v/$a.tar.gz"
    gh attestation verify "$a.tar.gz" --repo olegiv/ocms-go \
      --source-ref "refs/tags/$v" \
      --signer-workflow olegiv/ocms-go/.github/workflows/release.yml
  done
  mkdir "workstation-$v" "server-$v"
  tar -xzf ocms-darwin-arm64.tar.gz -C "workstation-$v"
  tar -xzf ocms-linux-amd64.tar.gz -C "server-$v"
)
```

`gh attestation verify` checks that the archive was built by this
repository's release workflow from that tag. It verifies the archive, not
the files in it, so it runs before they are extracted. Then set up the
server with the workstation's `ocmsctl` and the server's files:

```bash
w=workstation-$v s=server-$v
"$w/ocmsctl" bootstrap root@server.example.com --ctl "$s/ocmsctl" &&
  "$w/ocmsctl" deploy root@server.example.com --all --no-build --binary "$s/ocms"
```

`bootstrap` is what `make server-setup` runs, and the `deploy` installs the
CMS binary on the fresh server, as `make deploy ... RELEASE=local` does
above; it runs only when `bootstrap` worked. `bootstrap` installs only a
build of ocmsctl: the server test-runs the upload before it replaces its
tool, so a build it cannot run never replaces one that works. A deploy
refuses ocmsctl as `--binary`. For an ARM server, take `ocms-linux-arm64`
and add `--arch arm64` to both commands: ocmsctl refuses a file not built
for `--arch` (default `amd64`), and the server refuses one built for
another architecture. On a Linux workstation with the server's
architecture, one archive serves both: use its `ocmsctl` and `ocms` for
`--ctl` and `--binary`.

On a server the shell scripts set up, run `migrate` with the same `--ctl`
(and `--arch`) instead of `bootstrap`, which is what `make server-migrate`
runs, and leave out that deploy: after a migration, deploy as the next
paragraph does.

To update, download and verify the new release's two archives the same way,
run `bootstrap` with its `ocmsctl` first (a deploy refuses a server whose
ocmsctl speaks another protocol), then deploy its `ocms` with
`--no-build --binary` as under [Deploying](#deploying): to every site on the
shared file (`--shared-sites`, or `--all` while every site is on it), or to
one site on its own track by name, when the release carries the modules
that site requires.

`bootstrap`, `migrate` and `layout` refuse to replace a newer `ocmsctl`, or a
release with a build that has no release version, unless `--allow-downgrade`
(`SETUP_OPTS=--allow-downgrade` for `make server-setup`). `ocmsctl version`
prints the version Go recorded in a build: a release's tag, or for a build
from a checkout a version after the last tag it contains. A build of master
made after a release therefore counts as newer than that release, and going
back to the release takes `--allow-downgrade`. Installs are not coordinated:
run one at a time.

ocmsctl from a release download does not build: `--release` and a deploy
without `--no-build` need a checkout, and theme deploys upload the themes of
the site checkout in the working directory. `pull` writes into the working
directory, where its configuration says (see
[Copying production to development](#copying-production-to-development)):
run it in the checkout the snapshot is for.

## Adding a site

On the server, as root. The domain must exist as a Plesk vhost.
Use `/opt/ocms/bin/ocmsctl` for the examples if `/opt/ocms/bin` is outside
root's `PATH`.

```bash
ocmsctl site add example.com example_com
```

Arguments are the domain and the vhost's system user, which must not be root
(uid 0): every site operation runs with that user's rights, and a registered
site whose user is root is refused too. Options: `--port N`
(default: first free port from 8081), `--group G` (default `psaserv`),
`--dir PATH` (default `/var/www/vhosts/<domain>/ocms`; must stay under the
vhost).

It creates the directories, a `.env` with four generated secrets, the systemd
drop-ins, the application log in `/var/log/ocms/<site>/` and the registry
entry, regenerates logrotate, and prints the Nginx snippet. The site ID is the domain with `.` and `-` replaced by `_`.

Then:

1. **Finish `.env`.** In production oCMS refuses to start until these are set
   (or the matching `OCMS_REQUIRE_*` is explicitly `false`):

   ```bash
   OCMS_TRUSTED_PROXIES=127.0.0.1          # the nginx on this host
   OCMS_API_ALLOWED_CIDRS=203.0.113.0/24   # who may use API keys
   OCMS_HCAPTCHA_SITE_KEY=...              # or OCMS_REQUIRE_FORM_CAPTCHA=false
   OCMS_HCAPTCHA_SECRET_KEY=...
   ```

   Check `OCMS_EMBED_ALLOWED_ORIGINS` (every public hostname) and
   `OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS`. Back up `OCMS_MFA_KEY` with the database:
   without it, enrolled users can sign in only with recovery codes.

2. **Nginx.** Paste the printed snippet into Plesk → Websites & Domains →
   the domain → Apache & nginx Settings → Additional nginx directives, and leave
   "Proxy mode" unchecked. Install a Let's Encrypt certificate and enable the
   HTTP → HTTPS redirect in Plesk.

3. **First admin account.** Keep `OCMS_DO_SEED=false` in `.env`; seed once in the
   foreground:

   ```bash
   cd /var/www/vhosts/example.com/ocms
   sudo -u example_com env OCMS_ENV=development OCMS_DO_SEED=true /opt/ocms/bin/ocms
   ```

   Sign in at `https://example.com/admin/` as `admin@example.com` with
   `OCMS_SEED_ADMIN_PASSWORD` from `.env`, change the email and password, stop
   the process with Ctrl+C and delete `OCMS_SEED_ADMIN_PASSWORD` from `.env`.

4. **Start it for good.**

   ```bash
   systemctl enable --now ocms@example_com
   ocmsctl status
   ```

   `enable` is what brings the site back after a reboot.

`ocmsctl site remove <site>` disables the unit and removes the drop-in and the
registry entry, and its entry in the shared module policy. While the
registry lists a site, it keeps its drop-ins (the user it runs as) and its
shared policy entry: the removal stops and disables the unit, removes the
registry entry, and only then the policy entry and the drop-ins. Stopped
before the registry entry went, it can be run again. Stopped after, finish
by hand: delete the site's entry from `/opt/ocms/policy.json` (if any),
remove `/etc/systemd/system/ocms@<site>.service.d/`, run
`systemctl daemon-reload` and `ocmsctl init` (logrotate). A site selected
before a removal finished is not started (`start`, `restart`, deploys). The site's directory and its
`/opt/ocms/site-releases/<site>/` are left alone; `site add` refuses a site
whose ID still has a module policy there or in the shared one. To disable a
site without removing it, comment out its line in `/etc/ocms/sites.conf` and
run `systemctl disable --now ocms@<site>`: its entry in the shared policy
stays, since it starts the shared file again once it is back (restore the
line and `systemctl enable --now ocms@<site>`).

## Deploying

From the oCMS checkout:

```bash
make deploy HOST=root@server.example.com SITES="example_com blog_example_com" RELEASE=v0.33.0
make deploy HOST=root@server.example.com SITES="example_com blog_example_com" RELEASE=local
```

`RELEASE` names what to build: a core tag, or `local` for the checkout's
working tree as it is (any branch, uncommitted changes included). Without
`RELEASE`, or with the variable misspelt, `make deploy` stops before
`ocmsctl` runs (only `ocmsctl` itself has been built): nothing is built for
the server or uploaded. Only `DEPLOY_OPTS=--themes-only`, which installs no
binary, runs without it.

From a site repository (`include core/site.mk`), set the target once in the
site Makefile, before the include:

```make
DEPLOY_HOST  ?= root@server.example.com
DEPLOY_SITES ?= example_com
include core/site.mk
```

```bash
make deploy RELEASE=v0.33.0        # binary: that core tag, with this site's modules
make deploy RELEASE=local          # binary: core's working tree as it is
make deploy RELEASE=local DEPLOY_OPTS=--themes   # binary and custom/themes (only a site alone on the shared file)
make deploy DEPLOY_OPTS=--themes-only   # custom/themes and restart, any layout
make deploy RELEASE=v0.33.0 DEPLOY_OPTS=--build-only
```

A binary deploy reaches the site's track. When several sites share the shared
file, name them all (`DEPLOY_SITES=--shared-sites`), or deploy them from core:
see [layouts](#layouts).

`--dry-run` is supported by the local `bootstrap`, `deploy`, `pull`, `migrate`
and `layout` commands. Server commands reject it before changing anything.
Deploy requires named sites, `--all` or `--shared-sites` (every site on the
shared file).

Or call the tool directly (`make build-ctl` builds `bin/ocmsctl`):

```bash
ocmsctl deploy root@server example_com blog_example_com
ocmsctl deploy root@server --all                       # every site, while all are on the shared file
ocmsctl deploy root@server --shared-sites              # every site on the shared file
ocmsctl deploy root@server example_com --themes        # also its themes (only a site alone on the shared file)
ocmsctl deploy root@server example_com --themes-only   # themes and restart, no binary
ocmsctl deploy root@server example_com --no-build --binary ocms   # a release download
ocmsctl deploy root@server example_com --release v0.33.0   # build that core tag
ocmsctl deploy root@server example_com --dry-run       # print the commands only
```

To deploy a published release instead of a local build, download and verify it
as [From a release download](#from-a-release-download) shows, then use
`--no-build --binary <file>`. Or build the tag: `--release vX.Y.Z` (from the
core checkout, `make deploy ... RELEASE=vX.Y.Z`) builds that exact tag in a
temporary directory, for every site on the shared file (`--shared-sites`) or
for one site on its own track (add `--modules-from` for its modules).

### Site release tracks

Sites that run the same binary share `/opt/ocms/bin/ocms`. A site with custom
Go modules follows its own release track instead. On a server the shell
scripts set up, [`migrate`](#moving-from-the-shell-scripts) places every site
on one or the other. Afterwards, move a single site with:

```bash
/opt/ocms/bin/ocmsctl site launch tunisie_ru     # configured and running executable
/opt/ocms/bin/ocmsctl site pin tunisie_ru --require-module weather   # own track
/opt/ocms/bin/ocmsctl site share example_com     # back to the shared release
```

`site share` requires the site to run the shared release's bytes already,
so its next start runs what runs now (`layout shared --restart`, with `--pin`
for every site that keeps its own track, restarts it onto them), and to
answer its readiness check: a deploy that failed it leaves the site running
the new bytes, and the share waits until it is ready.
`site pin <site> --require-module <name>...` on a site with its own track
replaces what it requires with the modules named (name the complete list),
once its current release carries them; without `--require-module`, its
policy stays. To move several sites at once, use
[layouts](#layouts).

Adoption verifies that the configured file is the inode the process uses, or a
root-owned file with the same bytes (a site that joined the shared file
without a restart), checks all required modules, and records a checksum. It gives systemd one
managed drop-in that points at the scoped executable and verifies the PID
after daemon reload. It also moves the unit's output out of the site's
directory, where a legacy override often sends it, into
`/var/log/ocms/<site>/ocms.log` (see the layout above). The process keeps
writing to the old file until its next start; earlier lines stay there.
Deploys and rollbacks refuse a site launched by a drop-in ocmsctl did not
write (`migrate` adopts it), a plain `/opt/ocms/bin/ocms` (`migrate` replaces
it), and a site whose output goes to any other file, or whose log directory
someone besides root could change, or for which systemd reads an
environment file. `ocmsctl site log <site>...|--all` moves the output and
hands `.env` to oCMS without touching the release track; run it once on a
server whose sites an older ocmsctl set up (v0.33.0 or earlier wrote their
output into `logs/`; until this version, systemd read `.env`). Shared batch operations reject targets with
their own track: deploy and roll back such a site by name.

From a site checkout, use `make deploy RELEASE=TAG` with the intended stable
core tag. Core builds in temporary directories with the site's committed
`custom/modules`. It checks module registration and linkage and runs the
custom module tests. Install the Go, templ and Node toolchain required by the
chosen tag first. `DEPLOY_OPTS=--build-only` runs the actual build and checks
without SSH. `DEPLOY_OPTS=--dry-run` prints the command plan.

From the core checkout, `--release TAG` builds the tag with core's own
modules, for every site on the shared file or for one site on its own track. Add
`--modules-from <site checkout>` (repeatable; `MODULES_FROM=` in `make deploy`)
to build in those checkouts' committed `custom/modules` too: that is how one
exact tag becomes a shared file for a site with modules. A module, and every
file in its directory, comes from one checkout only; the build prints each
checkout's commit.

Scoped deployments check the server's module policy against the ELF artifact
before activation, including a prebuilt upload given with `--no-build`. Like
shared ones, they snapshot the database, then switch and restart the named
service. Successful activation checks readiness and the actual running
executable. Use a separate `--themes-only` deploy for the site's themes.

### Layouts

A layout says which sites run the shared file `/opt/ocms/bin/ocms`; every
other site has its own track. `ocmsctl layout` moves a migrated server to any
of these, and back:

| Layout | Move there | Deploy |
|---|---|---|
| Every site on its own | `make server-layout HOST=root@server LAYOUT=separate` | each site from its repository: `make deploy RELEASE=vX.Y.Z` |
| One site on its own, the others together | `make server-layout HOST=root@server LAYOUT=shared PIN=tunisie_ru` | tunisie_ru from its repository; the others from core: `make deploy HOST=root@server SITES=--shared-sites RELEASE=vX.Y.Z` |
| All sites on one shared file | `make server-layout HOST=root@server LAYOUT=shared SHARED_FROM=tunisie_ru LAYOUT_OPTS=--restart` | from core: `make deploy HOST=root@server SITES=--shared-sites RELEASE=vX.Y.Z MODULES_FROM=../ocms-go.tunisie` |

`LAYOUT=shared` puts every site on the shared file except those `PIN` names
(`--pin`, repeatable). `SHARED_FROM=<site>` (`--shared-from`) makes that
site's running executable the shared release; without it the current shared
release stays. `LAYOUT_OPTS=--plan` prints every move and restart and changes
nothing, apart from installing this `ocmsctl` on the server first. On the
server: `ocmsctl layout separate|shared [--pin SITE]... [--shared-from SITE]
[--require-module SITE:NAME]... [--restart] [--plan]`.

Without `--shared-from` the current shared release stays, and sites that run
other bytes restart onto it. After time in `separate`, it may be older than
what they run, and a newer build may have migrated their database: name the
site whose build should become the shared release with `--shared-from`, and
read the plan, which warns of these restarts.

- Leaving the shared file never restarts a site: it keeps running what it
  runs, now on its own track.
- A site joins the shared file without a restart when it runs the shared
  release's bytes. Otherwise it first restarts onto them on its own track.
- When `--shared-from` brings a new shared release, the sites already on the
  shared file that run other bytes restart onto it together, as in a deploy.
- A leaving site must run the shared release's bytes, and that release must
  carry what the site will require; the plan checks both for every leaving
  site before any moves.
- Every restart comes after a database snapshot and is followed by the health
  check, and happens only with `--restart`. Without it the command lists the
  sites it would restart and changes nothing.
- Every site must be running: the layout reads each process, and a site
  leaving the shared file is adopted from it. Interrupted at any point, the
  command can be run again to finish. A site that fails to start is left as a
  failed deploy leaves it: start it or roll it back, then run the layout again.
  A site that would end on the shared file without a restart must answer its
  readiness check; one that does not (a restart onto those bytes failed it)
  restarts again, as a repair, and the plan says so. The layout never reports
  success while a site it leaves on the shared file is not ready. A failed
  switch prints the rollback to the release in use before it: the shared
  file, like a site's own track, keeps a `previous` link, which every switch
  records, a retry (or the same bytes again under a new release name) leaves
  alone, and pruning keeps. The hint names only an installed release that
  carries the recorded modules and passes the executable rule below (the
  rollback itself also checks each site's log, as every rollback does);
  otherwise the output says so and points at `ocmsctl releases`.
- A layout that raises what a site on the shared file requires records the
  raise after its switch: if it stops in between, run it again with the same
  `--require-module` flags.
- A site back on its own track starts a new history there: `rollback <site>`
  without `--to` has no previous release until its next deploy of other
  bytes.
- A switch decides the way back (the previous link, the printed rollback)
  from the digest of the release it checked. If it cannot then remove a
  previous link that names that release, it warns and still restarts the
  sites. `rollback <site>` without `--to` then refuses, also once the link
  is removed, until a later switch records a release before: name another
  installed release with `--to`. While the directory cannot be written,
  even that rollback fails, before it switches.

The shared file carries a module policy, `/opt/ocms/policy.json`: what each
site on it requires (tunisie_ru: `weather`). A deploy, rollback or layout
change refuses a shared release without those modules, and a rollback without
`--to` goes to the newest older release that carries them and holds other
bytes (a release it cannot read stops it). Before a release becomes
current, deploys, rollbacks, layouts, `migrate`, `site pin` and `site share`
refuse an executable that cannot be read, is not a regular file every user
may execute, lies outside `/opt/ocms`, or sits in a directory under
`/opt/ocms` not every user may enter: the mode the shell scripts gave their
releases, and the one ocmsctl gives the directories it creates (0755,
whatever the umask: bootstrap, `init`, release directories and the
directories of the links it sets; a directory that exists keeps its mode).
A legacy executable that breaks the rule is refused, not changed. The check
is a best-effort precondition: it walks the directories that hold the
release file (for `site share` and a `migrate` that keeps the link, also
those leading to `/opt/ocms/bin/ocms`), not every symlink on the way, and
not an existing `/opt/ocms/releases` that `migrate` or `layout` puts a new
shared release into (if no site has started from there, check its mode
first). It does not predict systemd's credentials. A start it misses fails
behind the health check. A failed deploy then prints a `rollback --to` command only
when it can check the release before (other bytes, the modules the policy
records, the same rule); a failed rollback prints none; and a rollback runs
through the same launch path, so it cannot get round a directory the check
missed. A switch without restarts (the adoption `migrate` does, or a
`layout` without `--restart`) shows such a failure only at the sites' next
start. A site takes its requirement along when it moves between its own
track and the shared file. The policy holds only what is recorded:
`--require-module <site>:<name>` sets it for a site that leaves or stays on
the shared file; while the shared release changes, it may add modules for a
site that stays, not drop them. A site that joins, or keeps its own track,
brings its own track's policy: change that first with
`site pin <site> --require-module <name>...`, naming the complete list. Sites that share a build derive nothing from it, so
the plans of `layout` and `migrate` name the custom modules no policy requires
(core's own, such as `bookmarks`, aside: every build carries them; `migrate`
without `--layout` names those of the sites it adopts): protect those a site
uses.

A deploy or rollback on the shared track names every site on the shared file,
or uses `--shared-sites`. Naming some of them is refused: the others would
start the new release at their next start, without a database snapshot or a
health check. A stopped site whose unit launches the shared file counts too;
the deploy starts it. For the same reason `--themes` is refused while the shared file
serves several sites, since one checkout's themes would replace all of theirs:
deploy the binary, then each site's themes with `--themes-only`.

### Themes

`--themes` replaces the site's themes (`themes/` in the custom directory its
`.env` names) with this checkout's (`themes/` in `OCMS_CUSTOM_DIR`, read like
`pull` reads it below; default `custom/themes`). Symlinked theme directories
are followed and arrive as real files when their targets stay inside the
custom directory, outside its `modules/`. Links to developer configuration or
other files outside that tree abort deployment before upload. With a binary,
the server verifies and keeps the binary first (as
`/opt/ocms/releases/.staged-<sha256>`, which is not a release), then replaces
the themes, then makes the binary a release and restarts the sites once: a
binary that does not arrive intact leaves the themes alone too, and a deploy
that stops after staging leaves nothing `rollback` would pick. The themes upload is
unpacked beside the old themes and swapped in, so a broken upload leaves the old
set in place; themes you deleted locally disappear from the server. It refuses
to run when the local themes directory holds no theme (a directory with
`theme.json`).

Custom **modules** compile into a binary. Shared binaries must include the
modules for every site using that track. Scoped builds include the modules
provided by the named site's source. See [custom modules](custom-modules.md).

### Rolling back

On the server:

```bash
ocmsctl releases                           # * marks the current one
ocmsctl releases example_com               # the named site's release track
ocmsctl rollback --shared-sites            # the shared file's release before the current one
ocmsctl rollback example_com --to 20261113T101500Z-3728df6f
```

Rollback snapshots the named sites' databases, switches the selected track and
restarts them behind the same health and executable checks. Use a release
listed for that track. On the shared track, name every site on the shared file
(`--shared-sites`, or `--all` when every site is on it); a release without the
modules the shared policy requires is refused.
A successful deploy keeps the newest three managed releases and any releases
still needed by an effective unit, running process or a track's `previous`
link (shared or scoped).
On deployment failure, inspect database compatibility and use the printed
rollback command and backup location as appropriate.

## Operating sites

On the server, as root:

| Command | Does |
|---|---|
| `ocmsctl status [site...]` | unit state and health of the sites (all by default), then why each down site is down; exits 1 while one is down (a stopped site is not) |
| `ocmsctl start\|stop <site>...\|--all` | `systemctl start\|stop ocms@<site>`; stop refuses a site whose process uses a deleted `-shm` (see [Troubleshooting](#troubleshooting)) |
| `ocmsctl restart <site>...\|--all` | stop, start, require healthy (as a deploy does); the same refusal |
| `ocmsctl health <site>` | exit 0 when `/health` answers 200 |
| `ocmsctl site log <site>...\|--all` | send the unit's output to `/var/log/ocms/<site>/ocms.log` and let oCMS read `.env` itself, from its next start (see the layout); the release track stays as it is |
| `ocmsctl site pin <site>` / `site share <site>` | move a site to its own track, or back to the shared release (see [site release tracks](#site-release-tracks)) |
| `ocmsctl layout separate\|shared [--pin SITE]... [--shared-from SITE] [--restart] [--plan]` | move every site at once (see [layouts](#layouts)) |
| `ocmsctl logs <site> [-f] [--errors]` | the site's log file (`/var/log/ocms/<site>/ocms.log`), or the journal when it has none; `--errors`: the file `OCMS_ERROR_LOG_PATH` names. A file is read as the site user, and only a regular file |

Sites run only under systemd. To debug one in the foreground, stop its unit and
run the executable `ocmsctl site launch <site>` names as the site user from the
site directory: `/opt/ocms/site-releases/<site>/current` for a site on its own
track, `/opt/ocms/bin/ocms` for a site on the shared file.

## Backups

```bash
ocmsctl backup                # all sites
ocmsctl backup example_com
```

Per site, into its `backups/` (mode 0700, files 0600): a consistent snapshot of
the database taken while the site runs (`ocms_<time>.db.gz`, integrity-checked),
`uploads_<time>.tar.gz` and `custom_<time>.tar.gz` of the uploads and custom
directories the site's `.env` names. An archive appears under its
name only once it is complete. Everything is done as the site's own user, never
as root, so a directory a site user swapped for a symlink cannot redirect a root
write; an uploads or custom directory that is itself a symlink is archived
from its target, and one that holds `backups/` fails the backup.

For backups, pulls and pre-release snapshots, ocmsctl checks the completed
copy read-only. Structural damage fails the operation. On standard error,
`foreign_keys` counts broken references by relationship and `affected_rows`
counts distinct rows. For a `WITHOUT ROWID` table with multiple failing
relationships, SQLite cannot distinguish overlapping rows and the count
is `unknown`. `missing_translation_links` counts page, form, tag and category
links with either or both endpoints missing, once per link.

Review warnings and any `unavailable` checks before accepting a release.
Logical findings leave the recovery copy intact. No records are repaired
or removed. The snapshot stream contains only the compressed database.

No second process writes to a running site's database. The site writes the
snapshot itself, asked over a socket in a private directory beside its
database (`data/ocms.db.ocms-copy/`, the site user's alone), and sends it to
ocmsctl. A site that is not running is copied by ocmsctl while it holds the
database lock alone, so the site cannot start meanwhile (a start in that
moment fails, and systemd tries again). A site on a release from before these
copies is copied by a second, read-only process, which cannot checkpoint its
WAL or remove its `-wal` and `-shm` files; while `ocms migrate` or
`ocms mfa-reset` holds the database, that copy fails and the next run takes
it. A site whose copy service served copies before (its private directory
exists) and does not answer is not copied that way: the copy fails, so a
broken service is reported rather than hidden. No copy is made of a site
whose process uses a deleted `-shm` (see Troubleshooting). The same goes for
the snapshot `pull` copies and the one before a release, which are
integrity-checked too. Two production databases were damaged in December
2026 after a second process opened them; the cause is not proven, and this
removes that suspect. For the same reason, `ocms migrate` and
`ocms mfa-reset` refuse while any process has the database open: stop the
site first. A site on a release before v0.33.0 takes no database lock, so the
refusal cannot see it reopen its database later: keep such a site stopped for
the whole operation.

On Linux and macOS the socket stays at `<database>.ocms-copy/socket`
(mode 0600 inside a 0700 directory). If its absolute path exceeds 103
bytes, each process briefly creates a symbolic link to that directory
inside a private directory under `/tmp`. The server and ocmsctl can have
separate temporary directories (`PrivateTmp=true`). The socket and working
copies stay beside the database.

For long paths, **upgrade ocmsctl before oCMS**. The updated tool can
still take a read-only copy from a v0.37.0 site that never served copies.
The v0.37.0 tool cannot reach the new server's socket on a long path.
Short paths need no changes.

A backup fails, and keeps every earlier copy, when the site directory or its
database is missing or anything in it cannot be read. A site provisioned but
not yet started has no database, so its backup fails until it first runs. Only
after a successful backup are archives older than 30 days removed, and only the
tool's own (`ocms_<time>.db.gz`, `uploads_<time>.tar.gz`, `custom_<time>.tar.gz`)
of the kinds it just wrote: anything else you keep in `backups/` stays.

Each site operation root runs as the site user has a time limit: two hours for
a backup, one for a snapshot that `pull` copies, ten minutes for the snapshot
before a release and for themes, one minute for reading the site's settings. A
site can make one hang (its database replaced by a FIFO); past its
limit, the operation's whole process group is killed and the operation fails,
so a hung site cannot hold the deploy lock or stop the nightly backup of the
sites after it. A killed backup can leave `.partial-*` files or a `.snapshot-*`
directory in `backups/`; no restore or retention mistakes them for archives,
and you can delete them.

The cron file runs this nightly at 03:00 and logs to `/var/log/ocms-backup.log`.
Nobody reads that log, so a failed backup also prints one line outside it,
which cron mails when `MAILTO` is set, and calls the
[alert hook](#monitoring) with the status `BACKUP FAILED`; without a hook, the
next check prints the failure too. The error carries every part that failed.

Restore a database (never open a running site's database with `sqlite3`).
Each step runs only when the one before it worked, so a stop that ocmsctl
refuses leaves the database as it is. After the stop, the shell holds
ocmsctl's deploy lock, so no deploy starts the site while its files are
replaced, and it lets go just before the start. The files are replaced as the
site's user, never as root, as ocmsctl does: whatever the site's directory
holds (a link, say) reaches nothing that user cannot already change. The
damaged database and any `-wal` the stop left are kept under the time of the
restore. The backup is unpacked into a new file that only the site's user can
read, removed again if a step fails:

```bash
cd /var/www/vhosts/example.com/ocms &&
  ocmsctl stop example_com &&
  exec 9>>/run/ocms/deploy.lock && flock -n 9 &&
  systemctl show -p ActiveState --value ocms@example_com | grep -qxE 'inactive|failed' &&
  runuser -u example_com -- sh -ec '
    umask 077
    t=$(date -u +%Y%m%dT%H%M%SZ)
    tmp=$(mktemp data/.restore.XXXXXX)
    trap "rm -f $tmp" EXIT
    gunzip -c "backups/$1" > "$tmp"
    mv data/ocms.db "data/ocms.db.damaged-$t"
    if [ -e data/ocms.db-wal ]; then mv data/ocms.db-wal "data/ocms.db.damaged-$t-wal"; fi
    rm -f data/ocms.db-shm
    mv "$tmp" data/ocms.db' sh ocms_<time>.db.gz &&
  exec 9>&- &&
  ocmsctl start example_com
```

If a step fails while the shell holds the lock, it keeps the lock, and no file
was replaced unless the step that failed came after the replacement. (A deploy
that started the site between the stop and the lock fails the state check,
before any file is touched.) Put things right, then `exec 9>&-` and
`ocmsctl start example_com`.

## Monitoring

`ocmsctl check` runs from cron every 5 minutes:

| Unit state | Meaning | What the check does |
|---|---|---|
| `active`, `/health/ready` fails | running but unhealthy | reports it, restarts it at most 3 times per outage |
| `activating` | exits at startup; systemd keeps restarting it | reports it; a restart adds nothing |
| `failed` | systemd gave up, or a stop did not end cleanly | reports it; not restarted, it may have been stopped on purpose |
| cannot be read, or unexpected | `systemctl` failed or printed a state the check does not know | reports it with what `systemctl` said; not restarted |
| `inactive` | stopped or never started | skipped; an outage it was in is forgotten |
| `deactivating`, `reloading` | changing on request | judged on the next run; an outage it was in is kept |

It prints only when something changes: a site goes down, a restart is tried,
the restarts run out, the site recovers. Set `MAILTO=you@example.com` in
`/etc/cron.d/ocms` to get those by mail; a long outage does not mail every five
minutes. It exits 1 while any site is down. Without a hook (below), the check
also prints a failed backup, whose own output goes only to its log, so cron
mails that too.

If the three-minute check budget runs out, the next run resumes at the site
it reached. If that site consumed the whole budget on its own, the next
site gets a turn first.

The check looks at the sites under the deploy lock, so it never restarts a
site a deploy, layout or migration is changing. While one of them holds the
lock, the check skips the sites and reports nothing about them (alerts left
for it, such as a failed backup's, still go out). Once checks have found the
lock held for 30 minutes, the check reports `MONITOR FAILED` once, naming
when it began (`fuser -v /run/ocms/deploy.lock` shows which process holds
it), and exits 1 until it runs again; then it reports `recovered`.

For other channels create an executable `/etc/ocms/alert`; it is called with
the site ID, the status and a message:

| Status | Sent by |
|---|---|
| `DOWN`, `NEEDS ATTENTION`, `recovered` | the check, for a site; `NEEDS ATTENTION` also when it will not restart a down site whose process uses a deleted `-shm` |
| `BACKUP FAILED` | the nightly backup, for a site (a damaged copy, a copy refused because the site uses a deleted `-shm`, or a site whose copy service served copies before and does not answer), or for `_server` when it cannot select the sites |
| `MONITOR FAILED`, `recovered` | the check, for `_server`, when the check itself fails: the registry is missing or malformed, its state cannot be read or saved, it ran out of time (3 minutes), or the deploy lock has kept it from the sites for 30 minutes |

```bash
#!/bin/sh
# /etc/ocms/alert <site> <status> <message>
curl -fsS "https://api.telegram.org/bot<your-token>/sendMessage" \
  --data-urlencode "chat_id=<chat-id>" --data-urlencode "text=$2 $3" >/dev/null
```

The hook gets 30 seconds, and at the end of them its whole process group is
stopped (a `curl` it started included). When it fails, times out, or is there
but not an executable file, the event is printed with the reason and kept: each
check tries the kept events again, oldest first, before its own. A hook that
keeps failing is said once, and once more when it delivers again; the tries in
between are quiet. An event that reached only a backup's log is printed by the
next check, unless the hook takes it. About 20 events are
kept: past that, events a check already printed go, a site's older ones first
(its newest outage event stays), while one nobody has seen yet stays until a
check prints it. Once the hook
fails in a run, that run's later events wait for the next check. When the
restarts run out, `NEEDS ATTENTION` says why the last one failed, if it did. A
failure of the check itself is reported once, like an outage, while its state
can be read; when the state is what fails, on every run.

State is kept in `/run/ocms` (root only, cleared on reboot): `monitor.json`
and the lock that lets one check run at a time; a check that finds another
running leaves without a word. A `monitor.json` that does not parse is moved to
`monitor.json.corrupt`, replacing an earlier one, and reported; outages already
reported are then reported again. A site whose unit is not enabled does not
come back after a reboot, and the check skips it: `systemctl enable
ocms@<site>` is the safety net.

## Copying production to development

```bash
make pull HOST=root@server.example.com SITE=example_com
# or: ocmsctl pull root@server example_com [--no-db] [--no-uploads] [--no-logs]
#       [--themes] [--yes] [--db FILE] [--port N]
```

Each side's paths come from its own configuration. On the server, the site's
`.env` names its database, uploads and custom directory. Here, `pull` reads
what this checkout's server reads: the environment, then the file
`OCMS_ENV_FILE` names or `.env`, then the defaults (`data/ocms.db`, `uploads`,
`custom`, port 8080). A configuration it cannot read stops it. `--db` and
`--port` override the database and port; site-level `make pull` passes the
site's own values. `pull` asks the server for the site's paths with
`ocmsctl site paths`, and the server's rsync runs through `ocmsctl _send`, as
the site user: `pull` copies only what that user can read, whatever the site's
`.env` names. Update the server's ocmsctl (`make server-setup`) when you update
this checkout.

Production keeps running. The database arrives as an online snapshot and is
scrubbed before it replaces the local one; the uploads are mirrored (files are
compared by content, and local files the server lacks are deleted), the
site's `logs/` directory is copied (the error log when `OCMS_ERROR_LOG_PATH`
points there, and any unit output written there before `migrate`; the
managed unit log stays on the server, read it with `ocmsctl logs`), and
`--themes` copies the themes without
deleting local ones. Uploads are copied live, so a file uploaded during the pull may be
missing from the database copy or the reverse.

Only directories and regular files arrive: a symlink or special file on the
server is skipped, and the mirror removes any already in the local uploads.
`pull` checks both the configured uploads path and its resolved destination.
Both must stay inside the checkout, and the destination must not contain the
local database or custom directory. Before it changes anything,
also with `--yes`, it prints each local path it will write and where the path
came from (the environment, the env file, a flag or the default). The server's paths must be absolute and made of letters, digits and
`._@:/=-`, since they cross ssh.

Stop the local server first. oCMS and `pull` share a lock next to the database,
which protects it while the server runs or `pull` replaces it. The port check
also detects older servers listening on either loopback address. Use `--port N`
to check another port or `--port 0` to skip the port check. The database lock
still applies with either option.

The scrub ([sync-db-policy.sql](../cmd/ocmsctl/templates/sync-db-policy.sql)) deletes sessions, OAuth
tokens and codes, preview links, and site and page snippets. It clears webhook URLs, secrets and headers and
scheduled-task URLs and disables both; clears the hCaptcha secret; resets embed
providers. **The result is still production data**: it keeps password and API
key hashes, sealed MFA secrets, recovery-code hashes, content, form submissions
and logs.

## Troubleshooting

**A deploy reports a site `FAILED`.** The last lines of its log are in the
output; `ocmsctl logs <site>` shows more. Usual causes: a setting the new
version requires is missing from `.env`, the port is taken, or `data/` is not
writable by the site user. Fix it and `ocmsctl restart <site>`, or
`ocmsctl rollback`.

**`OCMS_SESSION_SECRET is not set` in a restart loop, but `.env` has it.** The
drop-in `/etc/systemd/system/ocms@<site>.service.d/instance.conf` is gone, so
the unit has no `User` or `WorkingDirectory`, and oCMS does not find `.env`.
Copy one from another site, adjust user and paths, then
`systemctl daemon-reload` and `ocmsctl restart <site>`. If the log says
`reading .env: ... permission denied`, `.env` is not the site user's: it must
be owned by that user, mode 600.

**502 Bad Gateway.** `ocmsctl status` shows whether the site answers on its
port; if it does, check `nginx -t` and the Plesk snippet.

**Nginx: duplicate location "/".** Plesk generates its own `location /`. Use
the printed snippet (`location ~ ^/(.*)$`) and leave "Proxy mode" unchecked.

**URLs with spaces or other encoded characters return 400.** The `proxy_pass`
line has a URI after the port (`.../$1$is_args$args`). Remove it:
`proxy_pass http://127.0.0.1:8081;`.

**Sites are down after a reboot.** Their units were never enabled:
`systemctl enable --now ocms@<site>` for each.

**The database copy service does not answer.** Check the site's log for
`database copies for ocmsctl unavailable`. Check that the site user owns
the private directory beside the database. For a long path, the site user
must be able to create a private directory and a symbolic link in `/tmp`
both inside the service and when running ocmsctl. Correct the reported
error, restart the site and retry the backup. A clean shutdown removes the
socket and directory. After a crash, restarting a compatible server reclaims
a stale socket. Keep the directory while the site is running. Removing it
can hide a failed service and allow a second process to open the database.

**Database corruption.** Every backup checks its copy's integrity. A
`BACKUP FAILED` naming an integrity check means the copy is damaged; as the
copy is consistent, the live database most likely is too. Do not open the live
database with `sqlite3` while the site runs. Keep the damaged files
(`ocms.db` and its `-wal`), then restore a backup as shown under
[Backups](#backups).

**A site uses a deleted -shm.** Its process keeps SQLite's WAL index in a
`-shm` file that has been deleted, and a graceful stop makes it checkpoint
through that stale index; a restart of such a process damaged a production
database in December 2026 (the mechanism is not proven). So `ocmsctl stop`,
`restart` and `site remove` refuse such a site, no backup or snapshot copies
it (`BACKUP FAILED`), and when the check finds it down, it reports it
`NEEDS ATTENTION` instead of restarting it (a site that answers is not
inspected). A deploy or rollback that finds such a site when it takes its
snapshot stops before switching, so the site stays on its release; if the
`-shm` is deleted only after the snapshot, the restart refuses the site with
the new release already linked, and the rescue's start below runs the new
one. ocmsctl looks at the process just
before it would stop or copy it: a `-shm` deleted after that is not seen. Any
other graceful stop, a reboot or a `systemctl stop` by hand included, has the
same effect: do not reboot the server while a site is in this state.

To end such a process without that checkpoint: take ocmsctl's deploy lock,
so neither a deploy nor the check starts the site meanwhile; freeze the unit;
copy its database, as the site's user, into a new directory; turn its
automatic restart off; kill its process; and start the site again only when
the copy passes its check. Each step runs only when the one before it worked,
and the shell lets go of the lock only after the start:

```bash
u=ocms@example_com d=/var/www/vhosts/example.com/ocms/data owner=example_com
dd=/run/systemd/system/$u.service.d
exec 9>>/run/ocms/deploy.lock && flock -n 9 &&
  r=$(runuser -u "$owner" -- mktemp -d /var/tmp/rescue.XXXXXX) &&
  systemctl freeze "$u" &&
  [ "$(systemctl show -p FreezerState --value "$u")" = frozen ] &&
  runuser -u "$owner" -- cp -p "$d/ocms.db" "$d/ocms.db-wal" "$r/" &&
  mkdir -p "$dd" && printf '[Service]\nRestart=no\n' > "$dd/zz-rescue.conf" &&
  systemctl daemon-reload &&
  [ "$(systemctl show -p Restart --value "$u")" = no ] &&
  systemctl kill --kill-whom=main --signal=SIGKILL "$u" &&
  timeout 30 sh -c "until systemctl show -p ActiveState --value $u | grep -qxE 'inactive|failed'; do sleep 1; done" &&
  runuser -u "$owner" -- sqlite3 "$r/ocms.db" "PRAGMA integrity_check;" | grep -qx ok &&
  rm "$dd/zz-rescue.conf" && systemctl daemon-reload &&
  systemctl start "$u" && systemctl thaw "$u" &&
  exec 9>&-
```

The killed process writes nothing more, so the files on disk stay those the
copy was made from, and the site starts on them. The final `thaw` only resets
the state systemd reports. If a step fails, nothing after it runs and the
shell keeps the lock:

- Before the kill: `systemctl thaw "$u"` resumes the site as it was; if the
  drop-in was written, `rm "$dd/zz-rescue.conf"` and `systemctl daemon-reload`
  too. Then `exec 9>&-`.
- After the kill, the site stays down. Run the check on the copy again to
  read its report: `runuser -u "$owner" -- sqlite3 "$r/ocms.db" "PRAGMA integrity_check;"`.
  If it reports damage, the copy and the same files on disk are damaged:
  replace them with a backup's as the restore above does: `cd "$d/.."`, then
  its `runuser` step (the site is already stopped, and the shell already
  holds the lock). If it prints an error instead, find out why the copy could not
  be read before going back to an older backup. Then remove the drop-in,
  `systemctl daemon-reload`, `systemctl start "$u"` and `exec 9>&-`.

## Security checklist

- [ ] Default admin password changed, `OCMS_SEED_ADMIN_PASSWORD` removed from `.env`
- [ ] `.env` is mode 600 and `OCMS_MFA_KEY` is backed up with the database
- [ ] `OCMS_TRUSTED_PROXIES` and `OCMS_API_ALLOWED_CIDRS` set
- [ ] `OCMS_EMBED_ALLOWED_ORIGINS` lists every public hostname
- [ ] TLS certificate installed, HTTP redirects to HTTPS
- [ ] Firewall leaves only 80 and 443 open; site ports listen on 127.0.0.1
- [ ] Units enabled (`systemctl is-enabled 'ocms@*'`)
- [ ] `/etc/cron.d/ocms` present, with `MAILTO` or an alert hook

## Moving from the shell scripts

A server the shell scripts set up launches each site through drop-ins written
by hand, keeps a plain binary at `/opt/ocms/bin/ocms`, sends each unit's
output into the site's `logs/`, and runs `backup-multi.sh` and
`healthcheck-multi.sh` from root's crontab. One command moves it over, and no
site restarts:

```bash
make server-migrate HOST=root@server MIGRATE_OPTS=--plan   # install ocmsctl, print the plan
make server-migrate HOST=root@server
```

It installs this `ocmsctl` (replacing the old script of that name) and runs
`ocmsctl migrate` on the server, which:

1. Reads what each site's process runs. Sites running the same executable
   share it as `/opt/ocms/bin/ocms`; when several builds run, the one most
   sites run is shared, and a tie needs `--pin`. Every other site gets its own
   track, which requires the custom modules its build has beyond the shared
   one (Tunisie: `weather`).
2. Gives those sites their own track (`site pin`), then makes the shared
   sites' executable a release and points `bin/ocms` at it. The plain file
   goes to `/opt/ocms/pre-migration/bin/`: it is no release, and no rollback
   returns to it. With no shared site it goes there too, and
   `layout shared --shared-from <site>` (or the first deploy to a newly added
   site) creates the link.
3. Moves the hand-written ExecStart drop-ins to `/opt/ocms/pre-migration/systemd/`,
   reloads systemd and checks that every unit still launches what it runs, at
   the same PID. A drop-in that sets ExecStart along with other settings stops
   the migration before any change.
4. Sends each unit's output to `/var/log/ocms/<site>/ocms.log` from its next
   start.
5. Writes `/etc/cron.d/ocms` (when there is none), then comments out root's
   crontab lines that run the two scripts, and replaces the scripts with ones
   that run no job: run by a crontab line a panel writes back, or by hand,
   they print where backups and checks run now and exit 1. Stopped between
   the two, the server runs both schedules until `migrate` runs again, never
   neither. The originals stay in `/opt/ocms/pre-migration/`. Then it runs
   `init`: unit template, logrotate. If `init` fails there, the error says so;
   fix the cause and run `ocmsctl init`.

To end in a chosen [layout](#layouts), add `LAYOUT` (with `PIN` or
`SHARED_FROM`):

```bash
make server-migrate HOST=root@server LAYOUT=separate
make server-migrate HOST=root@server LAYOUT=shared PIN=tunisie_ru \
  MIGRATE_OPTS="--require-module tunisie_ru:weather"
make server-migrate HOST=root@server LAYOUT=shared SHARED_FROM=tunisie_ru \
  MIGRATE_OPTS="--require-module tunisie_ru:weather --restart"
```

The adoption still restarts nothing; then `migrate` moves the server to the
layout. When the layout needs restarts and `--restart` is missing, it stops
after the adoption and names the sites it would restart. `--plan` prints both
parts.

It refuses before it changes anything (it only reloads systemd first, to
read each unit as it would start) when the registry lists no site, a
registered site is stopped, a running unit is not in the registry, a site runs
an executable that is not root's alone, a site's next start would not run
what runs now, or `/etc/cron.d/ocms` is there and is not the file `ocmsctl`
writes, as cron loads it (a plain file of root's with one link, writable by
root alone, with exactly that content), while the scripts' jobs are still to
be retired. Move such a file
aside first: the migration writes its own, whose backup and check replace
the scripts', and your lines (`MAILTO`) can go back into it afterwards.
Once the scripts are retired, a rerun, like `init`, only checks that the
cron file has an active line that runs `/opt/ocms/bin/ocmsctl backup` as
root and one that runs `/opt/ocms/bin/ocmsctl check`, in the form cron reads
there (`0 3 * * * root /opt/ocms/bin/ocmsctl backup --all`); `init` refuses
one without them before it changes anything. That check reads lines: it
cannot prove that cron runs the file. Interrupted
or killed at any point, it leaves every site launching what it runs; run it
again to finish. On a migrated server it finds everything done.

Choices: `--pin <site>` gives a site its own track whatever it runs, and
`--require-module <site>:<name>` sets a site's module policy: its own track's,
or its entry in the shared one. Without it, a site with its own track requires
the modules its build has beyond the shared build's, or, when no site shares,
beyond what every site's build has; a sharing site requires nothing. A pin an
earlier run left halfway keeps its policy. The plan names the custom modules
no policy will require (for example, pass `--require-module tunisie_ru:weather`).
What a sharing site requires is recorded before `bin/ocms` switches. On the
server itself:
`ocmsctl migrate [--plan] [--layout separate|shared ...]`.

Afterwards, check `ocmsctl status` and `ocmsctl releases`. The hand-named
folders in `/opt/ocms/releases/` and the old scripts in `/opt/ocms` stay
until you remove them; running sites may still use the former until their next
start.

Update site Makefiles to include `core/site.mk` and set `DEPLOY_HOST` and
`DEPLOY_SITES`; replace old deployment wrappers with `make deploy` or
`make pull`. The former deployment Make target and shell-specific flags are
no longer supported. The server registry supplies site directories and owners.

Build, CI and Fly.io scripts are independent of this systemd/Plesk workflow.
They remain available. The release checker under `scripts/deploy` is also
retained.

## For other projects

The logic is in `internal/sitectl`, which imports nothing from oCMS
(`TestSitectlIsApplicationAgnostic`); `cmd/ocmsctl/main.go` supplies the name,
paths, health endpoints, unit file and templates. A tool for another Go service
is a `main.go` of that size.
