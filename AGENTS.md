# Repository Guidelines

## Task execution and approvals

- Consolidate related implementation, fixes, tests, documentation and
  verification. Identify all required approvals upfront. Ask for any missing
  decisions and permissions in one message, naming each action, target and
  condition. Skip the request if the user already authorized everything.
- Complete the approved work end to end, including required CI and final
  verification. Do not ask again between steps. Only raise new decisions,
  changes that exceed the approved scope or blockers requiring user input.

## Git Safety (Hard Rule)

Require explicit user authorization in the current conversation for each
Git history or remote mutation, including `commit`, `tag`, `push`, `reset`,
`rebase`, `revert`, `merge`, `cherry-pick`, `am`, force-push,
`remote add/set-url/remove` and branch or tag deletion.

One reply can approve all listed actions or a subset. For example, “commit
these changes, push to origin/master and deploy to the specified target
after CI passes” authorizes all three steps in order. Wait for CI to pass
before deploying. A general goal such as “cut a release” does not authorize
unspecified actions.

- Leave local edits uncommitted unless the user authorizes a commit.
  Commit approval alone does not authorize a push, tag or deployment.
  Use `--no-verify` only for an explicitly requested commit because the
  repository pre-commit hook blocks non-interactive commits.
- Preserve the `PreToolUse` Git guard. A required tool prompt is separate
  from conversational approval. Do not duplicate it in chat.
- Per-machine setup: run `make install-git-guard` and install the
  `dsh-git-guard` bundle (Web GUI Plugins page, or via an agent) — see
  `docs/dsh-onboarding.md`.

## Code Review Rules

### Scope
- Review only lines changed in this pull request. Report pre-existing problems in unchanged code as a
  single note at the end, not as inline findings.
- Report P0 and P1 only when you can name the concrete input, environment or call path that triggers
  the failure. Do not report style, naming, formatting, speculative hardening or alternative designs.
- One finding per root cause. If a guard or validator has a class of bypasses, report the class once
  with two examples. Do not report a root cause that already has a reply on this pull request.

### Best-effort guards
- Components documented as best-effort tripwires (not security boundaries) are reviewed against their
  documented coverage list, not against every possible spelling of an input. Safe path: add the missing
  case to the coverage list and to its test table.
- Best-effort components: `dsh-git-guard/` (contract: `docs/dsh-onboarding.md`, "Behavior
  notes"). Ordinary Git spellings (`--delete`, option order, `remote rm`, global
  options such as `-C` and `--no-pager`) are in scope; shell-string evasions (wrappers, here-strings,
  command substitutions, dashed `git-*` executables) are documented limitations.

## Development Planning

- Use [oCMS Development](https://github.com/users/olegiv/projects/5) (owner `olegiv`, Project 5) for planned development. Before starting substantive work, check the Project and existing issues, then reuse the matching issue and Project item. Create an issue for new planned work; open issues are added automatically, but verify the item appears before updating it.
- Keep the issue's Project status current: **Backlog** for work awaiting triage or scoping, **Ready** once scoped, **In progress** when implementation starts, and **In review** when its PR is ready. Closing an issue sets **Done** automatically; reopening it returns it to **Backlog**. Local implementation without a review-ready PR stays **In progress**.
- Link implementation PRs to issues. Use `Closes #123` only when the PR completes that issue; use `Refs #123` for partial work. Keep planning in issues rather than duplicate draft Project cards.
- Preserve agreed priorities and release scope. Use the [release milestones](https://github.com/olegiv/ocms-go/milestones), and leave start dates, target dates and milestone due dates empty until explicitly agreed.

## Project Structure & Module Organization
- `cmd/ocms/`: application entrypoint (`main.go`).
- `internal/`: core runtime code (handlers, middleware, services, store, views, cache, scheduler).
- `modules/`: built-in pluggable modules (analytics, embed, privacy, migrator, etc.).
- `custom/`: user-defined modules/themes loaded at runtime.
- `web/`: shared templates and frontend assets (`static/js`, `static/scss`, `static/dist`).
- `internal/store/migrations/` and `internal/store/queries/`: DB migrations and SQL source for generated `*.sql.go` files.
- `docs/`: feature, deployment, and security documentation.
- `scripts/`: asset builds, deployment helpers, and code-quality/security wrappers.
- `site.mk`: shared Make targets for site-instance repos using `include core/site.mk`.

## Build, Test, and Development Commands
- `make dev`: build assets, generate templ files, and run the app.
- `make run`: run server only (fast local backend iteration).
- `make build` or `make build-prod`: build binaries into `bin/`.
- `make build-all-platforms`: cross-build Linux AMD64/ARM64 and macOS ARM64 binaries with CGO disabled; individual `build-linux-amd64`, `build-linux-arm64`, and `build-darwin-arm64` targets are also available.
- `make test`: run all Go tests (`go test -v ./...`).
- `make coverage` / `make coverage-html`: print test coverage or generate `coverage.out` and `coverage.html`.
- `make sqlc` / `make templ`: regenerate SQL query code (with row-close cleanup) or templ Go files.
- `make code-quality-local`: check Go toolchain consistency, run installed golangci-lint/nilaway, and run tests with a fallback session secret.
- `make security-audit-local`: run available govulncheck/npm audit scanners and write reports under `.audit/`.
- `make code-quality` / `make security-audit`: invoke the corresponding Claude command through the proxy wrapper.
- `make assets`: install npm deps, copy JS libs, compile SCSS/Tailwind.
- `make migrate-up` / `make migrate-down` / `make migrate-status`: manage SQLite migrations.
- `make migrate-create`: prompt for a migration name and create a SQL migration using goose.
- `make install-hooks`: enable repo hook(s) from `.githooks/`.
- In site-instance repos, `site.mk` automatically syncs custom modules before run/build/test targets. After a fresh core clone, run `make sync-modules` from every site owning modules before building a shared binary.

## Coding Style & Naming Conventions
- Go only: follow idiomatic Go, `gofmt`, and package-oriented structure.
- Linting is defined in `.golangci.yml`; run `golangci-lint run ./...` before PRs.
- Use `CamelCase` for exported identifiers, `mixedCaps` for internal names, and concise package names.
- Test files must end with `_test.go`; keep tests adjacent to implementation.
- Do not hand-edit generated files (`*_templ.go`, `*.sql.go`) without regenerating sources.

## Testing Guidelines
- Primary framework: Go `testing` package.
- Run full suite with `OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test ./...` (or `OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! make test`); `make test` does not supply a fallback secret.
- Add tests for new handlers, middleware, store queries, and module behavior.
- Prefer deterministic unit tests; cover edge cases and permission/security paths.

### Blog pagination and Recent Posts

- For changes to blog selection, ordering, pagination or Recent Posts, run
  `go test -count=1 -run '^(TestBlog|TestSidebar)' ./internal/store ./internal/handler`.
- Check visibility, language and publication times in Go. A post becomes
  eligible at its publication time. The Rattle proof starts with eligible
  IDs and dates and covers ordering and page selection only.
- Keep `internal/store/testdata/blog_rattle.json` independent of SQLite.
  Investigate mismatches against the [Rattle reference](internal/store/testdata/rattle/README.md)
  before changing the query or expected IDs. Never generate answers from the
  query under test. Use `OCMS_RATTLE_FEED` only for an optional comparison
  with a trusted build of the checked reference.

## Development MFA for Coding Agents

- Codex and Claude Code share `bin/ocms-dev-auth`; build it with
  `make build-dev-authenticator`. Follow `docs/dev-authenticator.md` for enrollment
  and private code delivery. Use the dedicated development account only.
- Check `status` before a login attempt. A missing enrollment is pending setup;
  do not repeatedly ask the owner to enter authenticator codes.
- Read each code file privately into the browser controller, fill once, submit
  once and remove it immediately. Keep seeds/codes out of chat, tool arguments,
  screenshots and repository files. Preserve required MFA and normal consent.
- Do not extract the owner's existing seed, reset their MFA or replace their
  authenticator. Preserve the owner's existing connections during agent tests.

## Commit & Pull Request Guidelines
- Commit style in history is imperative and concise (e.g., `Add CSP nonce wiring`, `Fix code quality issues`).
- Keep subject lines short and specific; group related changes per commit.
- PRs should include: purpose, key changes, test evidence (`make test`/lint output), and linked issues.
- For UI/template/theme changes, attach screenshots or short recordings.
- Ensure no absolute local paths are committed (`make check-no-absolute-paths`).
- Before tagging a release, run `make assets` and commit any regenerated sources; release CI rejects changes outside `web/static/dist`.
