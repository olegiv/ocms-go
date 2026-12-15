# Header and Footer Scripts

Use the built-in `snippets` module to add trusted HTML, JavaScript and CSS to a site or to one translation of a Page or Post. New installations and upgrades start with the module off.

## Enable and edit

1. In **Admin → Modules**, turn on **snippets** and enter your current administrator password. Each activation requires confirmation. While the module is active, **every signed-in administrator can change executable code without another password prompt**.
2. Open **Header and Footer Scripts** at `/admin/snippets` for site settings. For a single entry, expand the same section in the Page or Post editor. You can fill in both fields on first save, including on a draft.
3. Paste HTML fragments. **Head** and **Footer** each accept up to 64 KiB (65,536 UTF-8 bytes). Each line break counts as one byte. Save changes before opening **Preview with snippets**. Changes on published pages take effect on the next request.

Use markup appropriate to each insertion point. Put scripts, styles, metadata and other head elements in **Head**. Put visible markup such as buttons in **Footer**. Close containers, comments and raw-text elements such as `script`, `style`, `textarea`, `title` and `noscript`. Remove any NUL bytes. Leave out document-level tags (`html`, `head`, `body` and `base`), `plaintext` and CDATA. Script and style text must also omit `<!--` and `<script`. Use HTML script elements and place scripts and HTMX controls outside SVG titles. oCMS highlights invalid fields and retains your edits for correction. During rendering, oCMS skips an invalid stored fragment, logs a warning the first time it encounters it, and renders the other fragments.

| Field | Where it appears | Order |
|---|---|---|
| Head | Immediately before `</head>` | Theme and module assets, site Head, page Head |
| Footer | Immediately before `</body>` | Theme and module scripts, site Footer, page Footer |

Site settings apply to all compatible public HTML layouts, including lists, forms and public themed 404 pages. Entry settings apply to its public detail page while it is published. The interactive preview can also show snippets saved on drafts and scheduled pages. Each translation starts empty and follows its page ID through slug changes. Admin pages, APIs, and misses under other registered non-page namespaces omit snippets. Page aliases still redirect when the request reaches the frontend fallback. MCP results, feeds, Markdown and ordinary previews also omit snippets. Demo mode disables the feature.

For example, put this in **Footer** to test a click listener without an inline event handler.

```html
<button id="snippet-check" type="button">Check script</button>
<script>
  document.getElementById('snippet-check').addEventListener('click', event => {
    event.currentTarget.textContent = 'Script ran'
  })
</script>
```

oCMS stores HTML as text and never evaluates Go template expressions inside it. Default, Developer and Starter support both positions. [Opt a custom HTML layout in](custom-themes.md#header-and-footer-scripts) with `{{.EnableSnippets}}`.

## Examples

The [example pack](examples/snippets/) includes site-wide code highlighting with a Copy button and a table of contents for one article. It includes ready-to-paste Head and Footer files, a sample article with a Go code block and instructions for installing, checking and removing both examples.

## Preview and trust

**Preview with snippets** opens the latest saved content in a separate tab. A banner identifies the revision and warns that scripts can read it. The server sanitizes the isolated preview before adding the current trusted snippets. When a public page path is available, relative URLs that survive the preview sanitizer resolve against that path, including its language prefix. The sanitizer keeps only root-relative local assets (`/uploads/`, `/themes/`, `/static/`), as the editor inserts them, so a document-relative image or stylesheet such as `uploads/photo.png` does not appear in the preview. In-page `#anchor` links in this preview navigate to the public page at that anchor. Preview CSP still blocks connections, frame loads and form submissions. External script and stylesheet requests can reach their providers. Treat code that runs here as having access to the draft. Use [ordinary previews](editorial-review.md#session-previews) for reviewers and share links.

Review every script and its supplier. Code runs on the site origin with the privileges of the visitor, which may include your administrator session. Keep secrets out of snippets. Check consent requirements before adding tracking. Keep `OCMS_SANITIZE_PAGE_HTML=true` so other authors cannot add framework directives to ordinary content. Snippets intentionally bypass the body sanitizer.

## Content Security Policy

- Each response supplies a fresh nonce for every snippet `<script>`, replacing any supplied nonce. Inline scripts and external scripts use the same mechanism. Pin third-party versions and use Subresource Integrity with `crossorigin="anonymous"` when supported. Script attributes such as `type="module"`, `async`, `defer` and `referrerpolicy` are preserved.
- Use `addEventListener` inside a script. Native handlers such as `onclick` remain in the HTML and production CSP blocks them.
- An active HTML `<link rel="stylesheet" href="…">` with an explicit HTTPS URL adds its validated origin to that response's `style-src` only. Links in `template` or `noscript` and links in the SVG or MathML namespace grant no extra access. Relative styles use the existing policy. Wildcards, credentials and invalid hosts grant no additional access. Hostnames may contain at most 253 bytes, with up to 63 bytes per label. The stylesheet budget is 16 distinct origins and 2,048 bytes of CSP additions, including separators. An explicit HTTPS port of 443 counts as the same origin as the URL without a port. Page snippet edits share the budget with the site snippets, and an origin already supplied by the site costs nothing extra. Page edits with unchanged snippets can still save after a site edit exhausts the shared budget. The response applies the caps to emitted fragments, including after site edits or when it encounters older stored values. The server deduplicates warnings by page and limit until its warning cache fills and resets. Other lists, including `connect-src` and font sources, stay unchanged. Check the browser console if a dependency needs additional permissions.
- With [HTMX 4 hx-csp](https://four.htmx.org/extensions/hx-csp/), the server adds a matching `hx-nonce` to snippet elements carrying `hx-*` or `data-hx-*` attributes. Load HTMX followed by the matching extension. Put the following configuration in **Head** before the scripts to enable expression features such as `hx-on:click` without `unsafe-eval`.

```html
<meta name="htmx-config" content='extensions:"hx-csp",safeEval:true'>
```

The extension reads the same request nonce as your scripts. The browser exposes `hx-nonce` as an ordinary HTML attribute, so keep untrusted markup and CSS out of the page. Use the page sanitizer and load stylesheets only from trusted sources. oCMS strips pasted HTMX nonces and supplies a fresh value only to snippet elements with another HTMX attribute. It never adds one to ordinary page content.

For Alpine, use the CSP build (`@alpinejs/csp`) and its supported expressions. Avoid loading the same library from both the theme and a snippet.

## Conflicts, removal and recovery

Site settings and each entry have separate edit versions. If someone else saves first, review the saved snippets alongside your submitted text and reconcile the two before saving again. A failed page save rolls back the snippets too. The Security category of the Event Log records the actor, scope, page ID when applicable, version and changed field names. For HTTP changes, including deletion, the record includes the resolved client IP and request path. It omits the query string and snippet code. Background operations have no HTTP fields. If logging fails, the change rolls back. Permission refusals for snippet edits or site settings, including site saves blocked when the module is turned off, produce Security warnings with the account, role, client IP, path, reason and page ID when applicable. Repeated refusals are deduplicated within a short window.

If the module is turned off or you lose administrator access with the page editor open, the first save leaves the page and its snippets untouched. The editor keeps your page edits, including fields you cleared, and removes the snippet fields. An empty status field keeps the saved page status, or defaults to Draft when creating a page. The ordinary **Preview** button on validation, recovery and conflict forms opens the saved revision. Save again to apply the page edits.

To clear a field, erase its contents and save. To stop all snippets immediately, turn the module off. This keeps the stored code for reactivation. While the module is on, oCMS sends pages that can carry snippets with `Cache-Control: no-store` so CDNs and proxies that honor it do not cache copies that could keep serving removed snippets, and pages keep their usual caching behavior while the module is off. Deleting an entry removes its snippets. Page revisions, restores and content transfers exclude these settings. Keep your own reviewed copies if you need history. A production database pulled into development with `ocmsctl` has both snippet tables scrubbed.
