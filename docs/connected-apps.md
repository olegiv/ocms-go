# Connected apps and OAuth retention

Review which apps can access your account, revoke access and check how
long oCMS retains expired credentials and grant records.

## Account and administrator controls

Account → Connected apps (`/account/connected-apps`) lists the signed-in
account's OAuth connections and API keys with `mcp:access`, including revoked,
expired and currently unavailable entries. A grant is created at consent but is
a connection only once its code has been exchanged for a token; grants that
never issued one are not listed (nor in the `/admin/mcp` overview or the older
account security list), though revoking one by ID still works. Each class has independent
pagination, 25 rows per page. The view includes registered app/key name,
client metadata host/ID for OAuth, granted scopes, creation, last use and
expiry. API keys have no recorded client host. Registered names/hosts do not
verify a vendor; no raw credential, hash, lookup or key prefix is rendered.

The administrator's `/admin/mcp` overview adds account attribution and permits
revocation across accounts. Account management never gains that authority,
even for an administrator using their personal account page. It works with
the issuer disabled so old grants can still be revoked. A public-role account
may remove its own old access but cannot use MCP or manage another account.

Revocation accepts only a bounded form-body selector behind normal session,
current-user and CSRF protection. The service rechecks the actor's credential
version and current role inside the write transaction, then enforces target
ownership or explicit admin mode. Missing and foreign targets return 404.
Repeating revocation is safe; the grant's first revocation time is retained.
API keys are deactivated, not deleted. Security events record the actor and
non-secret selector. Demo mode blocks these credential mutations.

Revoking a grant/key rejects the next MCP request and invalidates its preview
links through the existing lifecycle triggers. It does not undo committed
content or delete drafts/revisions/review records. Already queued writes must
still pass the shared transaction-time authorization check. Reconnecting is a
separate normal login/MFA/consent flow; this page creates no credentials.

OAuth last use includes successful credential validation and token exchange,
with access-validation touches throttled to once per minute. API-key last use
retains the existing asynchronous authentication timestamp. Neither timestamp
proves a content mutation. Access still depends on current policy, role,
scopes and expiry. CIDR and IP-change revocation rules apply to API keys.

## Retention policy

The core scheduler registers `core:oauth_cleanup` every 15 minutes,
independently of whether the OAuth issuer is enabled. Existing scheduler
overrides and manual triggering apply. No new environment variable is needed.
One run has a five-second context deadline and one atomic transaction:

| Record class | Eligibility | Maximum deletions per run |
|---|---|---|
| Authorization codes | Expired for at least 24 hours | 250 |
| Token rows | Family expired or first revoked at least 30 days ago | 250 |
| OAuth-issued preview links | Same retired-family condition | 250 |
| Grant families | Same condition and no remaining code/token/preview children | 250 |
| Unredeemed grants | Created at least 24 hours ago, no token and no preview link (the code row goes with it) | 250 |
| Client metadata | Expired for at least 24 hours and no remaining grant | 250 |
| DCR admission rows | At least one hour old and either confirmed or no longer linked to a client | No per-run row limit |

The terminal family boundary is the earlier of absolute expiry and first
revocation. A recent revocation/expiry retains evidence. Every token row of
every still-active family is preserved, including spent refresh hashes and
expired/revoked access rows. Cleanup must never turn a matching-client refresh
replay into an unknown token that cannot revoke its active family.

Child records are drained in bounded batches before a grant is deleted, so
foreign-key cascades cannot expand that deletion without limit. A large family
may need several runs. Each run is repeatable; any statement/commit failure
rolls back all phases and reports no committed deletions. Logs contain counts
and failures, not credentials or article bodies. Unused expired client-cache
entries may still be evicted earlier by the existing registration-cap guard.

A dynamically registered client expires one day after registration unless it
redeems an authorization code. Successful redemption extends the client to
90 days from consent. A code issued before the registration expires keeps
its normal redemption window. Abandoned consent keeps the short client
lifetime, and retention removes the unredeemed grant before reclaiming its
client slot. Existing client expiry dates are preserved on upgrade.

The new migration adds indexes only; its rollback retains credentials and
content. Cleanup deletions themselves are not undone by rolling that migration
back. Use the site's normal database backup/recovery policy for retention data.
Other page provenance and idempotency policies remain unchanged.

## Verification and release boundary

Local tests cover ownership/admin isolation, stale actor versions/roles,
pagination, metadata projections, strict form parsing, CSRF, repeat revocation,
normal and revoked MCP access, preview invalidation, retention boundaries,
bounded child draining, concurrent refresh, replay after cleanup, cancellation,
statement/commit rollback and index down/up preservation. English/Russian
browser checks used synthetic accounts.
