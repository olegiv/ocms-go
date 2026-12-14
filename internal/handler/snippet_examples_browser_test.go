// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/store"
)

func TestSnippetExamplesBrowser(t *testing.T) {
	if os.Getenv("OCMS_TEST_SNIPPET_CDN") != "1" {
		t.Skip("set OCMS_TEST_SNIPPET_CDN=1 for the live CDN regression")
	}
	cli := requireChromeCLI(t)
	readExample := func(example, file string) string {
		body, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "snippets", example, file))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	fixture := map[string]string{
		"siteHead":   readExample("code-highlighting", "head.html"),
		"siteFooter": readExample("code-highlighting", "footer.html"),
		"pageHead":   readExample("table-of-contents", "head.html"),
		"pageFooter": readExample("table-of-contents", "footer.html"),
	}

	for _, themeName := range []string{"default", "developer", "starter"} {
		t.Run(themeName, func(t *testing.T) {
			// The fixture uses DefaultSecurityHeadersConfig(false) and enables
			// page HTML sanitizing on both the page write and public read paths.
			f := newSnippetFixture(t, themeName)
			f.enable(t)
			const goSource = `package main

import "fmt"

func main() {
    fmt.Println("Hello, oCMS!")
}`
			// TinyMCE Code Sample serializes the language class on the pre.
			const editorBlock = `<pre class="language-go"><code>` + goSource + `</code></pre>`
			const codeBody = `<h2>Go code samples</h2>` + editorBlock +
				`<h3>More code block formats</h3><pre class="language-go">` + goSource + `</pre>` +
				`<pre><code class="language-go">` + goSource + `</code></pre>`
			const articleBody = `<p class="sanitizer-probe">This guide takes a small Go program from source file to terminal output.</p>
<h2>Write the program</h2>
<p>Create a directory for this exercise and save the sample below as <code>main.go</code>. The package declaration and the <code>main</code> function make the file an executable program.</p>` + editorBlock + `
<p>The program imports <code>fmt</code> from the standard library. Its only action is to print a greeting followed by a newline.</p>
<h3>Run the program</h3>
<p>Open a terminal in the directory where you saved the file. Run <code>go run main.go</code> to compile and execute the program in one step.</p>
<p>If the terminal cannot find the file, check the current directory and the spelling of the filename before running the command again.</p>
<h2>Check the output</h2>
<p>The greeting appears in the terminal before the prompt returns. Compare it with the string in the source file to confirm that you ran the right program.</p>
<h3>Check the output</h3>
<p>Change the greeting, save the file and rerun the same command. The output should now show your new message. Keep this program handy when you want to try a short Go example.</p>`
			publishExamplePage(t, f, "code-sample", "Code sample", codeBody)
			articleID := publishExamplePage(t, f, "go-guide", "Go guide", articleBody)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/admin/") {
					r = withUser(r, f.admin)
				}
				f.handler.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			fixture["origin"] = server.URL
			// Default renders through the templ layout; the others use their HTML layouts.
			fixture["themeMarker"] = `link[href^="/themes/` + themeName + `/static/css/theme.css"]`
			if themeName == "default" {
				fixture["themeMarker"] = "main article.fe-article"
			}
			fixture["articleEditor"] = fmt.Sprintf("/admin/pages/%d", articleID)
			args, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			browser := openAdminChrome(t, cli, "snippet-examples-"+themeName, server.URL+"/admin/snippets")
			browser(t, "run-code", "async page => {\nconst fixture = "+string(args)+";\n"+snippetExamplesBrowserScript+"\n}")
		})
	}
}

func publishExamplePage(t *testing.T, f *snippetFixture, slug, title, body string) int64 {
	t.Helper()
	f.request(t, f.admin, "/admin/pages", url.Values{
		"title": {title}, "slug": {slug}, "body": {body}, "status": {"published"},
		"page_type": {"page"}, "language_code": {"en"},
	}, http.StatusSeeOther)
	published, err := store.New(f.db).GetPageBySlug(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	if published.Status != "published" {
		t.Fatalf("page %s has status %q, want published", slug, published.Status)
	}
	return published.ID
}

const snippetExamplesBrowserScript = `
const assert = (condition, message) => { if (!condition) throw new Error(message); };
const submit = async (path, form, button, head, footer) => {
    await form.locator('#snippet-head').fill(head);
    await form.locator('#snippet-footer').fill(footer);
    const [saved] = await Promise.all([
        page.waitForResponse(response => response.url() === fixture.origin + path && response.request().method() === 'POST'),
        form.getByRole('button', { name: button, exact: true }).click(),
    ]);
    assert(saved.status() === 303, 'Snippet save returned ' + saved.status() + ' for ' + path);
};
await submit('/admin/snippets', page.locator('form[action="/admin/snippets"]'), 'Save snippets', fixture.siteHead, fixture.siteFooter);
await page.goto(fixture.origin + fixture.articleEditor);
const editor = page.locator('form:has(#editor)');
await editor.locator('summary').filter({ hasText: 'Header and Footer Scripts' }).click();
await submit(fixture.articleEditor, editor, 'Update Page', fixture.pageHead, fixture.pageFooter);

const context = page.context();
await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: fixture.origin });
const visitor = await context.newPage();
await visitor.addInitScript(() => {
    window.snippetCSPViolations = [];
    document.addEventListener('securitypolicyviolation', event => {
        window.snippetCSPViolations.push(event.effectiveDirective + ' ' + event.blockedURI);
    });
});
const failures = [];
visitor.on('console', message => { if (message.type() === 'error') failures.push(message.text()); });
visitor.on('pageerror', error => failures.push(error.message));
visitor.on('requestfailed', request => failures.push(request.url() + ' ' + request.failure()?.errorText));
visitor.on('response', response => { if (response.status() >= 400) failures.push(response.status() + ' ' + response.url()); });
visitor.on('request', request => {
    if (new URL(request.url()).pathname === '/csp-report') failures.push('CSP report: ' + request.postData());
});

const openPublic = async (path, enabled) => {
    const response = await visitor.goto(fixture.origin + path);
    assert(response?.status() === 200, 'Could not load ' + path + ': ' + failures.join('\n'));
    const policy = await response.headerValue('content-security-policy');
    const scriptSrc = policy?.match(/(?:^|;\s*)script-src ([^;]+)/)?.[1];
    assert(/^'self' 'nonce-[^']+'$/.test(scriptSrc), 'Expected production script-src, got ' + scriptSrc);
    const styleSrc = policy?.match(/(?:^|;\s*)style-src ([^;]+)/)?.[1];
    assert(styleSrc?.includes('https://cdn.jsdelivr.net') === enabled, 'Unexpected style-src on ' + path + ': ' + styleSrc);
    assert(await visitor.locator(fixture.themeMarker).count() === 1,
        'Rendered the wrong theme on ' + path);
};
const checkErrors = async () => {
    const violations = await visitor.evaluate(() => window.snippetCSPViolations);
    assert(failures.length === 0 && violations.length === 0,
        visitor.url() + '\n' + failures.concat(violations).join('\n'));
};
const checkHighlighting = async count => {
    await checkErrors();
    assert(await visitor.locator('main pre > code.hljs:has(.hljs-keyword)').count() === count,
        'Expected highlight.js tokens in ' + count + ' code blocks');
    assert(await visitor.getByRole('button', { name: 'Copy', exact: true }).count() === count, 'Expected one Copy button per block');
    assert(await visitor.locator('link[rel="stylesheet"][href*="@highlightjs/"]').evaluate(link => link.sheet !== null),
        'highlight.js stylesheet did not load');
};

await openPublic('/code-sample', true);
await checkHighlighting(3);
await visitor.bringToFront();
await visitor.getByRole('button', { name: 'Copy', exact: true }).first().click();
await visitor.getByRole('button', { name: 'Copied', exact: true }).waitFor();
assert(await visitor.evaluate(async () => navigator.clipboard.readText()) === await visitor.locator('main pre code').first().textContent(),
    'Clipboard did not contain the original code');
const contents = visitor.getByRole('navigation', { name: 'Contents', exact: true });
assert(await contents.count() === 0, 'Contents leaked to the code sample page');
await checkErrors();

await openPublic('/go-guide', true);
await checkHighlighting(1);
assert(await visitor.locator('.sanitizer-probe').count() === 0, 'Page HTML was not sanitized');
assert(await contents.count() === 1, 'Expected one Contents nav on the article');
const links = await contents.getByRole('link').evaluateAll(nodes => nodes.map(link => {
    const target = document.getElementById(decodeURIComponent(link.hash.slice(1)));
    return [link.textContent, link.hash, target?.textContent];
}));
const expected = [
    ['Write the program', '#write-the-program', 'Write the program'],
    ['Run the program', '#run-the-program', 'Run the program'],
    ['Check the output', '#check-the-output', 'Check the output'],
    ['Check the output', '#check-the-output-2', 'Check the output'],
];
assert(JSON.stringify(links) === JSON.stringify(expected), 'Wrong Contents links: ' + JSON.stringify(links));
assert(await contents.evaluate(nav => nav.nextElementSibling?.id) === 'write-the-program', 'Contents is not before the first heading');
await contents.getByRole('link', { name: 'Check the output', exact: true }).last().click();
await visitor.waitForURL(fixture.origin + '/go-guide#check-the-output-2');
assert(await visitor.locator('h3#check-the-output-2:target').count() === 1, 'Clicking the Contents link did not reach the heading');
await checkErrors();

await page.goto(fixture.origin + '/admin/modules');
const [disabled] = await Promise.all([
    page.waitForResponse(response => response.url() === fixture.origin + '/admin/modules/snippets/toggle' && response.request().method() === 'POST'),
    page.locator('[data-module="snippets"] .toggle-switch').first().click(),
]);
assert(disabled.ok() && (await disabled.json()).active === false, 'Module did not turn off');
for (const path of ['/code-sample', '/go-guide']) {
    await openPublic(path, false);
    assert(await visitor.locator('main pre code').count() > 0, 'Original content missing from ' + path);
    assert(await visitor.locator('.ocms-example-copy, .ocms-example-toc, code.hljs, [src*="@highlightjs/"], [href*="@highlightjs/"]').count() === 0,
        'An example survived deactivation on ' + path);
    await checkErrors();
}
await visitor.close();
return 'oCMS browser step passed';
`
