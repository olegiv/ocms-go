// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Command ocmsctl deploys and operates oCMS sites. The same binary runs on a
// development machine (bootstrap, deploy, pull) and on the server (everything
// else); internal/sitectl holds the logic, this file the oCMS specifics.
package main

import (
	"context"
	"debug/buildinfo"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/olegiv/ocms-go/internal/dbfile"
	"github.com/olegiv/ocms-go/internal/dbsnapshot"
	"github.com/olegiv/ocms-go/internal/sitectl"
)

var (
	//go:embed templates/ocms@.service
	unitTemplate []byte
	//go:embed templates/sync-db-policy.sql
	scrubSQL string
	//go:embed templates/env.tmpl
	envTemplate string
	//go:embed templates/dropin.tmpl
	dropInTemplate string
	//go:embed templates/nginx.tmpl
	proxyTemplate string
)

const usage = `ocmsctl deploys and operates oCMS sites.

On your machine (host is an ssh destination: root@server or an ssh alias):
  ocmsctl bootstrap <host> [--tool-only]   install ocmsctl and prepare the server
        [--ctl FILE] [--arch amd64|arm64] [--allow-downgrade]
  ocmsctl migrate <host> [--plan]          install ocmsctl on a server the shell scripts
        [--pin SITE]... [--require-module SITE:NAME]...   set up, and migrate it (below)
        [--layout separate|shared [--shared-from SITE] [--restart]]
  ocmsctl layout <host> separate|shared    install ocmsctl on a migrated server and move
        [--pin SITE]... [--shared-from SITE] [--require-module SITE:NAME]...
        [--restart] [--plan]               it to that layout (below)
  ocmsctl deploy <host> <site>...|--all|--shared-sites   build, upload, install, restart,
                                           health-check
        [--themes | --themes-only] [--no-build] [--binary FILE] [--arch amd64|arm64]
        (--themes with a binary: only a site alone on the shared file)
  ocmsctl deploy <host> <site> --release TAG [--build-only]
        (from core: <site>...|--shared-sites [--modules-from SITE_CHECKOUT]...)
  ocmsctl pull <host> <site>               copy a scrubbed production snapshot here
        [--no-db] [--no-uploads] [--no-logs] [--themes] [--yes] [--db FILE] [--port N]
        (paths and port as this checkout's server reads them: environment, .env)
  Add --dry-run to print the commands instead of running them. bootstrap,
  migrate and layout install --ctl (default bin/ocmsctl-linux-<arch>), which,
  like a deploy's binary, must be built for --arch (default amd64); they refuse
  to replace a newer ocmsctl on the server unless --allow-downgrade.
  ocmsctl version                          print this build's version

On the server, as root:
  ocmsctl site add <domain> <user> [--port N] [--group G] [--dir PATH]
  ocmsctl site remove <site>               unregister; the site's data stays
  ocmsctl migrate [--plan] [--pin SITE]... [--require-module SITE:NAME]...
        [--layout separate|shared [--shared-from SITE] [--restart]]
                                           give every site a managed launch of what it
                                           runs (shared release or own track), move its
                                           output to /var/log/ocms and replace the shell
                                           scripts' cron jobs; no site restarts; then,
                                           with --layout, run layout (below)
  ocmsctl layout separate|shared [--pin SITE]... [--shared-from SITE]
        [--require-module SITE:NAME]... [--restart] [--plan]
                                           separate: every site its own track; shared:
                                           every site but the pinned ones on bin/ocms,
                                           the release --shared-from SITE runs if named;
                                           restarts only with --restart, after snapshots
  ocmsctl site pin <site> [--require-module NAME]  adopt the running executable
  ocmsctl site share <site>                put a site running the shared release's bytes
                                           back on the shared release
  ocmsctl site launch <site>               configured and running executable
  ocmsctl site log <site>...|--all         send the unit's output to /var/log/ocms/<site>/
  ocmsctl status [site...]                 unit state and health (all sites by default);
                                           exits 1 while a site is down
  ocmsctl start|stop <site>...|--all       stop refuses a site that uses a deleted -shm
  ocmsctl restart <site>...|--all          stop, start, require healthy
  ocmsctl health <site>
  ocmsctl logs <site> [-f] [--errors]
  ocmsctl releases [site]                  installed releases, * marks the current one
  ocmsctl rollback <site>...|--all|--shared-sites [--to RELEASE]
  ocmsctl backup [site...]                 all sites by default
  ocmsctl check [site...]                  monitor for cron; restarts unhealthy sites

Used by deploy and pull over ssh: init, install, themes, snapshot, site show,
site paths, _send.
`

// newApp returns the oCMS deployment: a Plesk-style server with one binary in
// /opt/ocms shared by every site under /var/www/vhosts.
func newApp() *sitectl.App {
	return &sitectl.App{
		Name:          "ocms",
		Root:          "/opt/ocms",
		ConfDir:       "/etc/ocms",
		SystemdDir:    "/etc/systemd/system",
		CronFile:      "/etc/cron.d/ocms",
		LogrotateFile: "/etc/logrotate.d/ocms",
		StateDir:      "/run/ocms",
		LogDir:        "/var/log/ocms",
		SitesBase:     "/var/www/vhosts",
		DefaultGroup:  "psaserv",
		BasePort:      8081,
		HealthPath:    "/health",
		ReadyPath:     "/health/ready",
		// internal/config's keys and defaults (TestSettingsFollowTheServerConfig).
		DB:             sitectl.Setting{Name: "db", Env: "OCMS_DB_PATH", Default: "data/ocms.db", FilePath: dbfile.Path},
		Uploads:        sitectl.Setting{Name: "uploads", Env: "OCMS_UPLOADS_DIR", Default: "uploads"},
		Custom:         sitectl.Setting{Name: "custom", Env: "OCMS_CUSTOM_DIR", Default: "custom"},
		ErrorLog:       sitectl.Setting{Name: "errorlog", Env: "OCMS_ERROR_LOG_PATH"},
		Port:           sitectl.Setting{Name: "port", Env: "OCMS_SERVER_PORT", Default: "8080"},
		EnvFileEnv:     "OCMS_ENV_FILE",
		EnvPrefix:      "OCMS_",
		ThemesPath:     "themes",
		ThemeFile:      "theme.json",
		LogsPath:       "logs", // templates/env.tmpl: OCMS_ERROR_LOG_PATH
		Unit:           unitTemplate,
		EnvTemplate:    envTemplate,
		DropInTemplate: dropInTemplate,
		ProxyTemplate:  proxyTemplate,
		ScrubSQL:       scrubSQL,
		Stdout:         os.Stdout,
		Stderr:         os.Stderr,
		Exec:           sitectl.RunCmd,
		LookupEnv:      os.LookupEnv,
		LockDatabase:   dbfile.Lock,
		CopyRunning:    copyRunning,
		ToolVersion:    stampedToolVersion,
		ServerArch:     runtime.GOARCH,
		VerifyModules:  verifyModules,
		ListModules:    listModules,
		// Core's own custom modules, which every build carries
		// (TestBuiltinModulesAreCoresOwn keeps this list in step).
		BuiltinModules: []string{"bookmarks"},
		// The shell scripts' cron jobs, which migrate retires.
		LegacyScripts: []string{"backup-multi.sh", "healthcheck-multi.sh"},
		HealthTimeout: 30 * time.Second,
		Settle:        3 * time.Second,
		Now:           time.Now,
	}
}

func main() {
	runOnWhenDetached()
	// A write to a closed standard output or error (a dropped ssh session)
	// is an error to handle, not a signal that kills a site-user child
	// mid-notice and fails a copy that succeeded (TestIgnoresSIGPIPE).
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, newApp(), os.Args[1:], os.Stdin)
	stop()
	if err != nil {
		// check and status print what they find before they return these.
		if !errors.Is(err, sitectl.ErrSitesDown) && !errors.Is(err, sitectl.ErrReported) {
			_, _ = fmt.Fprintln(os.Stderr, "ocmsctl:", err)
		}
		os.Exit(1)
	}
}

// runOnWhenDetached keeps a command running when the ssh session that
// started it ends: a deploy whose connection drops between stopping and
// starting the sites must still start them. Without this, the lost terminal
// (SIGHUP) or the next line printed to it (SIGPIPE) would end the process.
// The signals are caught, not ignored, so the commands it runs get the usual
// behaviour back; one already ignored (nohup) stays ignored, for them too.
func runOnWhenDetached() {
	caught := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{syscall.SIGHUP, syscall.SIGPIPE} {
		if !signal.Ignored(sig) {
			signal.Notify(caught, sig)
		}
	}
}

// parse reads flags wherever they appear among the arguments and returns the
// rest, so `deploy host site --themes` works as well as `deploy --themes ...`.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// euid is replaced in tests.
var euid = os.Geteuid

// needRoot guards the commands that change the server.
func needRoot() error {
	if euid() != 0 {
		return errors.New("run this as root")
	}
	return nil
}

func run(ctx context.Context, app *sitectl.App, args []string, stdin io.Reader) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = io.WriteString(app.Stdout, usage)
		return nil
	}
	command := args[0]
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	all := fs.Bool("all", false, "every registered site")
	sharedSites := fs.Bool("shared-sites", false, "every site on the shared file")
	dryRun := new(bool)
	if command == "bootstrap" || command == "deploy" || command == "pull" || command == "migrate" || command == "layout" {
		fs.BoolVar(dryRun, "dry-run", false, "print the commands instead of running them")
	}
	fs.DurationVar(&app.HealthTimeout, "health-timeout", app.HealthTimeout, "how long a restarted site gets to answer")

	// sites resolves the remaining arguments to registry entries; with
	// defaultAll, no arguments means every site.
	sites := func(rest []string, defaultAll bool) ([]sitectl.Site, error) {
		if len(rest) == 0 && !*all && !defaultAll {
			return nil, errors.New("name at least one site, or use --all")
		}
		return app.Pick(rest, *all || len(rest) == 0)
	}
	one := func(rest []string) (sitectl.Site, error) {
		if len(rest) != 1 {
			return sitectl.Site{}, fmt.Errorf("%s takes exactly one site", command)
		}
		return app.Site(rest[0])
	}

	switch command {
	case "version":
		_, err := fmt.Fprintln(app.Stdout, versionLine())
		return err

	case "bootstrap":
		return runBootstrap(ctx, app, fs, args[1:], dryRun)

	case "deploy":
		return runDeploy(ctx, app, fs, args[1:], all, sharedSites, dryRun)

	case "_deploy-check", "_deploy-themes":
		return runDeployProtocol(ctx, app, fs, command, args[1:], all, sharedSites, stdin)

	case "pull":
		o := sitectl.PullOpts{Confirm: stdin}
		noDB := fs.Bool("no-db", false, "skip the database")
		noUploads := fs.Bool("no-uploads", false, "skip uploads/")
		noLogs := fs.Bool("no-logs", false, "skip logs/")
		fs.BoolVar(&o.Themes, "themes", false, "also copy the themes")
		fs.StringVar(&o.LocalDB, "db", "", "local database to replace (default: the checkout's)")
		fs.IntVar(&o.LocalPort, "port", 0, "local server port that must be free (default: the checkout's); 0 skips the check")
		fs.BoolVar(&o.Yes, "yes", false, "do not ask before overwriting local data")
		rest, err := parse(fs, args[1:])
		if err != nil || len(rest) != 2 {
			return errors.Join(err, errors.New("usage: ocmsctl pull <host> <site> [--no-db] [--no-uploads] [--no-logs] [--themes] [--yes] [--db FILE] [--port N]"))
		}
		fs.Visit(func(f *flag.Flag) { o.NoPortCheck = o.NoPortCheck || f.Name == "port" && o.LocalPort == 0 })
		o.Host, o.Site, o.DryRun = rest[0], rest[1], *dryRun
		o.DB, o.Uploads, o.Logs = !*noDB, !*noUploads, !*noLogs
		return app.Pull(ctx, o)

	case "migrate":
		return runMigrate(ctx, app, fs, args[1:], dryRun)

	case "layout":
		return runLayout(ctx, app, fs, args[1:], dryRun)

	case "init":
		if rest, err := parse(fs, args[1:]); err != nil || len(rest) != 0 {
			return errors.Join(err, errors.New("usage: ocmsctl init"))
		}
		if err := needRoot(); err != nil {
			return err
		}
		return app.Init(ctx)

	case "site":
		return runSite(ctx, app, fs, all, args[1:])

	case "status", "list":
		rest, err := parse(fs, args[1:])
		if err != nil {
			return err
		}
		picked, err := sites(rest, true)
		if err != nil {
			return err
		}
		return app.List(ctx, picked)

	case "start", "stop", "restart", "rollback", "install":
		return runLifecycle(ctx, app, command, fs, all, sharedSites, args[1:], stdin)

	case "releases":
		rest, err := parse(fs, args[1:])
		if err != nil || len(rest) > 1 {
			return errors.Join(err, errors.New("usage: ocmsctl releases [site]"))
		}
		if len(rest) == 1 {
			site, err := one(rest)
			if err != nil {
				return err
			}
			return app.PrintSiteReleases(site)
		}
		return app.PrintReleases()

	case "health", "logs", "themes", "snapshot":
		follow := fs.Bool("f", false, "follow the log")
		fs.BoolVar(follow, "follow", false, "follow the log")
		errorsOnly := fs.Bool("errors", false, "show the error log")
		rest, err := parse(fs, args[1:])
		if err != nil {
			return err
		}
		if command == "themes" {
			// Selected under the lock, like a lifecycle command's sites.
			return app.WithDeployLock(func() error {
				site, err := one(rest)
				if err != nil {
					return err
				}
				return app.InstallThemes(ctx, site, stdin)
			})
		}
		site, err := one(rest)
		if err != nil {
			return err
		}
		switch command {
		case "health":
			return app.Health(ctx, site)
		case "logs":
			return app.Logs(ctx, site, 100, *follow, *errorsOnly)
		default:
			return app.Snapshot(ctx, site)
		}

	case "backup", "check":
		rest, err := parse(fs, args[1:])
		if err != nil {
			return err
		}
		if command == "check" {
			if err := needRoot(); err != nil {
				return err
			}
		}
		// Every site (cron's --all) is selected inside, so that a broken
		// registry reaches the alert hook. A wrong site name is the
		// caller's mistake and fails here.
		var picked []sitectl.Site
		if len(rest) > 0 {
			picked, err = sites(rest, false)
			if err != nil {
				return err
			}
		}
		pick := func() ([]sitectl.Site, error) {
			if picked != nil {
				return picked, nil
			}
			return sites(rest, true)
		}
		if command == "backup" {
			return app.Backup(ctx, pick)
		}
		return app.Check(ctx, pick)

	case sitectl.SiteOpCommand:
		// Internal: one site operation, run as the site user by a root
		// ocmsctl. See sitectl.SiteOpCommand.
		if len(args) != 3 {
			return errors.New("usage: ocmsctl _site <operation> <directory>")
		}
		return app.SiteOp(ctx, args[1], args[2], stdin, app.Stdout)

	case sitectl.SendCommand:
		// Internal: the server half of pull's rsync. See sitectl.Send.
		if len(args) < 2 {
			return errors.New("usage: ocmsctl _send <site> <rsync server arguments>")
		}
		site, err := app.Site(args[1])
		if err != nil {
			return err
		}
		return app.Send(ctx, site, args[2:], stdin)
	}
	return fmt.Errorf("unknown command %q (see ocmsctl help)", command)
}

// runMigrate runs migrate on this server, or with a host, installs this
// ocmsctl there and runs it on that server.
func runMigrate(ctx context.Context, app *sitectl.App, fs *flag.FlagSet, args []string, dryRun *bool) error {
	o := sitectl.MigrateOpts{Required: map[string][]string{}}
	var forward []string
	fs.BoolVar(&o.Plan, "plan", false, "print the plan and change nothing")
	pinFlag(fs, "a site that gets its own track whatever it runs (repeatable)", &o.Pin, &forward)
	requireModuleFlag(fs, o.Required, &forward)
	fs.Func("layout", "separate or shared: the layout to move to after the adoption", func(target string) error {
		o.Target = target
		forward = append(forward, "--layout", target)
		return nil
	})
	var layout sitectl.LayoutOpts
	layoutFlags(fs, &layout, &forward)
	tool := toolFlags(fs)
	rest, err := parse(fs, args)
	if err != nil || len(rest) > 1 {
		return errors.Join(err, errors.New("usage: ocmsctl migrate [<host>] [--plan] [--pin SITE]... [--require-module SITE:NAME]... [--layout separate|shared [--shared-from SITE] [--restart]]"))
	}
	o.SharedFrom, o.Restart = layout.SharedFrom, layout.Restart
	if len(rest) == 1 {
		if o.Restart {
			forward = append(forward, "--restart")
		}
		if o.Plan {
			forward = append(forward, "--plan")
		}
		return app.MigrateServer(ctx, rest[0], tool(), forward, *dryRun)
	}
	if *dryRun {
		return errors.New("on the server, use --plan")
	}
	if err := needRoot(); err != nil {
		return err
	}
	return app.Migrate(ctx, o)
}

// layoutFlags registers the flags layout and migrate --layout share.
// --shared-from goes into forward, for the server, as it is set.
func layoutFlags(fs *flag.FlagSet, o *sitectl.LayoutOpts, forward *[]string) {
	fs.Func("shared-from", "site whose running executable becomes the shared release", func(id string) error {
		o.SharedFrom = id
		*forward = append(*forward, "--shared-from", id)
		return nil
	})
	// Its value is known after parsing: --restart=false, or a later one,
	// undoes an earlier --restart. The runner forwards the result.
	fs.BoolVar(&o.Restart, "restart", false, "allow the restarts the layout needs")
}

// requireModuleFlag registers --require-module SITE:NAME (repeatable).
func requireModuleFlag(fs *flag.FlagSet, required map[string][]string, forward *[]string) {
	fs.Func("require-module", "SITE:NAME, a module a site requires (repeatable)", func(value string) error {
		id, name, ok := strings.Cut(value, ":")
		if !ok || id == "" || name == "" {
			return fmt.Errorf("--require-module %q: want SITE:NAME", value)
		}
		required[id] = append(required[id], name)
		*forward = append(*forward, "--require-module", value)
		return nil
	})
}

// pinFlag registers --pin SITE (repeatable).
func pinFlag(fs *flag.FlagSet, usage string, pins *[]string, forward *[]string) {
	fs.Func("pin", usage, func(id string) error {
		*pins = append(*pins, id)
		*forward = append(*forward, "--pin", id)
		return nil
	})
}

// runLayout runs layout on this server, or with a host, installs this
// ocmsctl there and runs it on that server.
func runLayout(ctx context.Context, app *sitectl.App, fs *flag.FlagSet, args []string, dryRun *bool) error {
	o := sitectl.LayoutOpts{Required: map[string][]string{}}
	var forward []string
	fs.BoolVar(&o.Plan, "plan", false, "print the plan and change nothing")
	pinFlag(fs, "with shared: a site that keeps or gets its own track (repeatable)", &o.Pin, &forward)
	requireModuleFlag(fs, o.Required, &forward)
	layoutFlags(fs, &o, &forward)
	tool := toolFlags(fs)
	rest, err := parse(fs, args)
	usage := errors.New("usage: ocmsctl layout [<host>] separate|shared [--pin SITE]... [--shared-from SITE] [--require-module SITE:NAME]... [--restart] [--plan]")
	if err != nil || len(rest) < 1 || len(rest) > 2 || rest[len(rest)-1] != "separate" && rest[len(rest)-1] != "shared" {
		return errors.Join(err, usage)
	}
	if len(rest) == 2 {
		if o.Restart {
			forward = append(forward, "--restart")
		}
		if o.Plan {
			forward = append(forward, "--plan")
		}
		return app.LayoutServer(ctx, rest[0], tool(), append([]string{rest[1]}, forward...), *dryRun)
	}
	if *dryRun {
		return errors.New("on the server, use --plan")
	}
	if err := needRoot(); err != nil {
		return err
	}
	o.Target = rest[0]
	return app.Layout(ctx, o)
}

func runBootstrap(ctx context.Context, app *sitectl.App, fs *flag.FlagSet, args []string, dryRun *bool) error {
	tool := toolFlags(fs)
	toolOnly := fs.Bool("tool-only", false, "only replace ocmsctl on an existing server")
	rest, err := parse(fs, args)
	if err != nil || len(rest) != 1 {
		return errors.Join(err, errors.New("usage: ocmsctl bootstrap <host> [--arch amd64|arm64] [--ctl FILE] [--tool-only] [--allow-downgrade]"))
	}
	if *toolOnly {
		return app.UpdateController(ctx, rest[0], tool(), *dryRun)
	}
	return app.Bootstrap(ctx, rest[0], tool(), *dryRun)
}

// toolFlags adds the flags that name the ocmsctl build bootstrap, migrate
// and layout install; the returned func reads them after parsing.
func toolFlags(fs *flag.FlagSet) func() sitectl.ToolInstall {
	arch := fs.String("arch", "amd64", "server architecture")
	binary := fs.String("ctl", "", "Linux build of ocmsctl (default bin/ocmsctl-linux-<arch>)")
	allow := fs.Bool("allow-downgrade", false, "replace a newer ocmsctl on the server with this older build")
	return func() sitectl.ToolInstall {
		t := sitectl.ToolInstall{Binary: *binary, Arch: *arch, AllowDowngrade: *allow}
		if t.Binary == "" {
			t.Binary = "bin/ocmsctl-linux-" + t.Arch
		}
		return t
	}
}

// versionLine is what `ocmsctl version` prints: the module version Go
// recorded in this build (a release's tag; a pseudo-version, possibly
// +dirty, for a build from a checkout; (devel) without VCS information),
// then the commit when Go recorded one.
func versionLine() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "ocmsctl (unknown)"
	}
	line := "ocmsctl " + info.Main.Version
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 12 {
			line += " (commit " + s.Value[:12] + ")"
		}
	}
	return line
}

// toolPackage is the main package of ocmsctl, which Go records in every
// build: what bootstrap requires of --ctl, and a deploy refuses as --binary.
const toolPackage = "github.com/olegiv/ocms-go/cmd/ocmsctl"

// stampedToolVersion reads the module version Go recorded in a build of
// ocmsctl at path, without running it, and fails for any other file: the
// CMS binary from the same archive included.
func stampedToolVersion(path string) (string, error) {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s is not a Go build of ocmsctl: %w", path, err)
	}
	if info.Path != toolPackage {
		return "", fmt.Errorf("%s is a build of %s, not ocmsctl: pass the ocmsctl from the server's archive", path, info.Path)
	}
	return info.Main.Version, nil
}

func runDeployProtocol(ctx context.Context, app *sitectl.App, fs *flag.FlagSet, command string, args []string, all, sharedSites *bool, stdin io.Reader) error {
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := needRoot(); err != nil {
		return err
	}
	if command == "_deploy-themes" {
		if *all || *sharedSites || len(rest) == 0 {
			return errors.New("theme deployment requires named sites")
		}
		return app.WithDeployLock(func() error {
			sites, err := app.Pick(rest, false)
			if err != nil {
				return err
			}
			return app.DeployThemes(ctx, sites, stdin)
		})
	}
	if len(rest) == 0 || len(rest) == 1 && !*all && !*sharedSites {
		return errors.New("deployment preflight requires a mode and targets")
	}
	sites, err := pickTargets(ctx, app, rest[1:], *all, *sharedSites)
	if err != nil {
		return err
	}
	switch rest[0] {
	case "auto", "shared", "scoped", "binary-themes":
		if err := app.CheckDeployTargets(ctx, sites, rest[0]); err != nil {
			return err
		}
	case "themes":
	default:
		return fmt.Errorf("unknown deployment mode %q", rest[0])
	}
	_, err = fmt.Fprintln(app.Stdout, sitectl.DeployProtocol)
	return err
}

func runDeploy(ctx context.Context, app *sitectl.App, fs *flag.FlagSet, args []string, all, sharedSites, dryRun *bool) error {
	o := sitectl.DeployOpts{}
	arch := fs.String("arch", "amd64", "server architecture")
	tag := fs.String("release", "", "build an exact core release tag (from a site checkout, with its modules)")
	var modulesFrom []string
	fs.Func("modules-from", "with --release from core: also build in this site checkout's committed modules (repeatable)", func(dir string) error {
		modulesFrom = append(modulesFrom, dir)
		return nil
	})
	buildOnly := fs.Bool("build-only", false, "build and verify a tagged release without SSH")
	build := fs.String("build", "", "build command (default: make build-linux-<arch>)")
	noBuild := fs.Bool("no-build", false, "upload the binary as it is")
	fs.StringVar(&o.Binary, "binary", "", "Linux binary to upload (default bin/ocms-linux-<arch>)")
	fs.BoolVar(&o.Themes, "themes", false, "also replace the sites' themes with this checkout's")
	fs.BoolVar(&o.ThemesOnly, "themes-only", false, "replace themes and restart; leave the binary alone")
	timeout := app.HealthTimeout
	rest, err := parse(fs, args)
	if err != nil || len(rest) == 0 {
		return errors.Join(err, errors.New("usage: ocmsctl deploy <host> <site>...|--all|--shared-sites [--themes|--themes-only] [--no-build]"))
	}
	o.Host, o.Sites, o.All, o.Shared, o.DryRun, o.Arch = rest[0], rest[1:], *all, *sharedSites, *dryRun, *arch
	if app.HealthTimeout != timeout {
		o.HealthTimeout = app.HealthTimeout
	}
	if *tag != "" {
		if *build != "" || *noBuild || o.Binary != "" {
			return errors.New("--release supplies its own build and binary")
		}
		return runTaggedDeploy(ctx, app, o, *tag, *arch, *buildOnly, modulesFrom)
	}
	if *buildOnly || len(modulesFrom) > 0 {
		return errors.New("--build-only and --modules-from require --release")
	}
	if o.Binary == "" {
		o.Binary = "bin/ocms-linux-" + *arch
	}
	if *build == "" {
		*build = "make build-linux-" + *arch
	}
	if !*noBuild {
		o.Build = strings.Fields(*build)
	}
	return app.Deploy(ctx, o)
}

// runLifecycle handles server commands that install or switch running binaries.
func runLifecycle(ctx context.Context, app *sitectl.App, command string, fs *flag.FlagSet, all, sharedSites *bool, args []string, stdin io.Reader) error {
	release := fs.String("to", "", "release to roll back to (default: the one before the current)")
	sum := fs.String("sha256", "", "SHA-256 of the binary on standard input")
	stage := fs.Bool("stage", false, "install: verify and keep the binary, switch to nothing")
	staged := fs.Bool("staged", false, "install: switch to the kept binary with --sha256, read none")
	scoped := fs.Bool("scoped", false, "install: require a managed site pin")
	shared := fs.Bool("shared", false, "install: require the shared release track")
	withThemes := fs.Bool("with-themes", false, "install: apply theme archive on stdin before activating")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := needRoot(); err != nil {
		return err
	}
	if *withThemes && (command != "install" || !*staged || *stage || *scoped || *all || len(rest) == 0 || stdin == nil) {
		return errors.New("theme archive installation requires a staged shared binary and named sites")
	}
	if command == "install" && *stage {
		if len(rest) > 0 || *all || *sharedSites || *staged || *scoped || *shared {
			return errors.New("install --stage takes no site")
		}
		return app.WithDeployLock(func() error { return app.Stage(stdin, *sum) })
	}
	// install may name no site while none runs the shared file: the
	// binary becomes the shared release for the sites added later.
	selects := command != "install" || len(rest) > 0 || *all || *sharedSites
	if selects && len(rest) == 0 && !*all && !*sharedSites {
		return errors.New("name at least one site, or use --all or --shared-sites")
	}
	return app.WithDeployLock(func() error {
		// Selected under the lock: a removal or layout cannot change the
		// sites between their selection and their use.
		var picked []sitectl.Site
		if selects {
			var err error
			if picked, err = pickTargets(ctx, app, rest, *all, *sharedSites); err != nil {
				return err
			}
		}
		switch command {
		case "start":
			return app.Start(ctx, picked)
		case "stop":
			return app.Stop(ctx, picked)
		case "restart":
			return app.Restart(ctx, picked)
		}
		mode := ""
		if *scoped {
			if *shared || *all || len(picked) != 1 {
				return errors.New("scoped installation requires one named site")
			}
			mode = "scoped"
		} else if *shared || *all || *sharedSites || *withThemes {
			mode = "shared"
		}
		if mode != "" {
			if err := app.CheckReleaseTargets(ctx, picked, mode); err != nil {
				return err
			}
		}
		if command == "rollback" {
			return app.Rollback(ctx, *release, picked)
		}
		if *staged {
			var themes io.Reader
			if *withThemes {
				themes = stdin
			}
			return app.InstallStaged(ctx, *sum, picked, themes)
		}
		return app.Install(ctx, stdin, *sum, picked)
	})
}

// pickTargets resolves a command's sites: those named, every registered
// site (--all) or every site on the shared file (--shared-sites).
func pickTargets(ctx context.Context, app *sitectl.App, rest []string, all, shared bool) ([]sitectl.Site, error) {
	if shared {
		if all || len(rest) > 0 {
			return nil, errors.New("--shared-sites takes no site and no --all")
		}
		group, err := app.SharedGroup(ctx)
		if err == nil && len(group) == 0 {
			err = errors.New("no site runs the shared file")
		}
		return group, err
	}
	return app.Pick(rest, all)
}

// runSite handles registration and per-site provisioning commands.
func runSite(ctx context.Context, app *sitectl.App, fs *flag.FlagSet, all *bool, args []string) error {
	spec := sitectl.SiteSpec{}
	var required []string
	fs.Func("require-module", "required custom module for the pin (repeatable)", func(name string) error {
		required = append(required, name)
		return nil
	})
	fs.IntVar(&spec.Port, "port", 0, "port (default: first free one from 8081)")
	fs.StringVar(&spec.Group, "group", "", "group of the site's files (default psaserv)")
	fs.StringVar(&spec.Dir, "dir", "", "site directory (default /var/www/vhosts/<domain>/ocms)")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(rest) >= 1 && rest[0] == "log":
		if err := needRoot(); err != nil {
			return err
		}
		sites, err := app.Pick(rest[1:], *all)
		if err != nil {
			return err
		}
		return app.MoveSiteLogs(ctx, sites)
	case len(rest) == 3 && rest[0] == "add":
		if err := needRoot(); err != nil {
			return err
		}
		spec.Domain, spec.User = rest[1], rest[2]
		return app.AddSite(ctx, spec)
	case len(rest) == 2 && rest[0] == "share":
		if err := needRoot(); err != nil {
			return err
		}
		site, err := app.Site(rest[1])
		if err != nil {
			return err
		}
		return app.ShareSite(ctx, site)
	case len(rest) == 2 && rest[0] == "remove":
		if err := needRoot(); err != nil {
			return err
		}
		site, err := app.Site(rest[1])
		if err != nil {
			return err
		}
		return app.RemoveSite(ctx, site)
	case len(rest) == 2 && rest[0] == "show":
		site, err := app.Site(rest[1])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(app.Stdout, site)
		return err
	case len(rest) == 2 && rest[0] == "paths":
		site, err := app.Site(rest[1])
		if err != nil {
			return err
		}
		return app.SitePaths(ctx, site)
	case len(rest) == 2 && (rest[0] == "pin" || rest[0] == "launch"):
		site, err := app.Site(rest[1])
		if err != nil {
			return err
		}
		if rest[0] == "launch" {
			return app.LaunchStatus(ctx, site)
		}
		if err := needRoot(); err != nil {
			return err
		}
		return app.PinSite(ctx, site, required)
	}
	return errors.New("usage: ocmsctl site add <domain> <user> | site remove/show/paths/pin/share/launch <site> | site log <site>...|--all")
}

// copyRunning has the oCMS server running on the database at db send a copy
// of it (internal/dbsnapshot), so ocmsctl need not open a live database.
// Nothing answering is a release without copies only when none ever served
// copies of this database; otherwise the service is broken or restarting,
// and the copy fails rather than falling back to a read-only one.
func copyRunning(ctx context.Context, db string, w io.Writer) error {
	err := dbsnapshot.Copy(ctx, db, w)
	if !errors.Is(err, dbsnapshot.ErrNotServing) {
		return err
	}
	if dbsnapshot.HasServed(db) {
		return fmt.Errorf("%w, though it served copies of this database before (%s): see the site's log; if it was killed and now runs a release from before in-process copies, remove that directory: %w", sitectl.ErrCopyServiceDown, dbsnapshot.Dir(db), err)
	}
	return errors.Join(sitectl.ErrNoOwnCopy, err)
}
