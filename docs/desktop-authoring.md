# Connected-app draft authoring

Use a connected MCP client to create, revise and translate drafts. Review
the saved revisions in oCMS before publishing.

## Workflow

1. An administrator enables MCP Server and **Enable draft authoring**. Connect
   the app to the site's `/api/mcp` endpoint using fresh login, MFA when required
   and consent for `mcp:access` plus `mcp:drafts` only. Existing API-key policy
   also applies; broad page-write permission is unnecessary.
2. Ask for `get_site_info`, `get_page_draft_schema` and `get_authoring_context`
   with selected source/example references. The three prompts also have tool
   equivalents for clients that do not support MCP prompts/resources.
3. Review the proposed text, references, existing taxonomy and media. Approve
   saving a draft. The agent chooses one UUID `request_id`, retaining it for
   retries, and calls `create_draft_page`.
4. Inspect `issues`, `revision`, `admin_url` and `preview_url`. Open the URLs in
   a signed-in editor session. Anonymous visitors cannot open draft content.
   Previews are pinned to the saved revision. Sharing requires a separate,
   user-requested `create_preview_link`; anyone holding that URL can read the
   snapshot until it expires or is revoked.
   Copy the complete share URL including `#...`. A JavaScript-enabled browser
   opens it through the credential-free landing and body-only redemption;
   never move that fragment into a path or query parameter.
5. To continue in another app, connect with the same oCMS user and scopes,
   use `list_my_drafts`/`get_my_draft`, then update with a new request UUID and
   the last-read `base_revision`. Foreign-user drafts remain inaccessible,
   including with an admin account. Re-read on a revision conflict.
6. For translation, read the source revision, author the target text, then call
   `create_translation_draft`. A changed source text or existing target-language
   member prevents creation. Review source freshness with
   `get_translation_status`.

The agent cannot publish, schedule, delete, switch ownership or opt another
page into AI editing. Publishing remains a deliberate human editor action.
See [draft authoring](draft-authoring.md) for retries, quotas and provenance,
and [editorial review](editorial-review.md) for checks, revision comparisons and
secure sharing.

## Client verification

For each client, record its version, the tested commit or image, account
role and non-secret settings. Verify normal save/read/update/translation, the
same lost-response retry, two apps on one user's draft, a stale editor revision,
foreign and published-page denial, disabled-toggle denial, anonymous preview
denial and revoke → refusal → reconnect. Check the complete structured error
and text fallback, annotations, prompt/tool parity and log redaction. Deactivate
all temporary test keys afterwards. Use a dedicated test account and preserve
existing connections.
Record unavailable client capabilities as pending.

Also verify the saved revision after another edit, anonymous
session-preview denial, explicit sharing only, anonymous share rendering,
revocation/expiry and publication invalidation. Check theme/privacy headers,
private sibling isolation, claim acknowledgment, revision comparison,
translation freshness and stale publish/schedule rejection. Confirm upstream
request URLs and referrers contain no share credential, inspect application
and proxy error logs, and keep HTTP body dumps disabled.
