// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/olegiv/ocms-go/internal/store"
)

// This opt-in test fetches SRI-pinned CDN assets in a disposable browser.
func TestSnippetBrowser(t *testing.T) {
	if os.Getenv("OCMS_TEST_SNIPPET_CDN") != "1" {
		t.Skip("set OCMS_TEST_SNIPPET_CDN=1 for the live CDN regression")
	}
	cli := requireChromeCLI(t)
	f := newSnippetFixture(t, "default")
	f.enable(t)
	createPublishedLanguagePage(t, f.db, "example", "en", f.admin.ID)
	createDraftPage(t, f.db, f.admin.ID)
	draft, err := store.New(f.db).GetPageBySlug(t.Context(), "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	const head = `<meta name="htmx-config" content='extensions:"hx-csp",safeEval:true'>
<script nonce="replace-me">window.siteProbe = "site"</script>
<link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/leaflet@1.9.4/dist/leaflet.css" crossorigin="anonymous" integrity="sha384-sHL9NAb7lN7rfvG5lfHpm643Xkcjzp4jFvuavGOndn6pjVqS6ny56CAt3nsEVT4H">
<script src="https://cdn.jsdelivr.net/npm/htmx.org@4.0.2/dist/htmx.min.js" crossorigin="anonymous" integrity="sha384-6NzMyCdh08UZ4b4M17SJJKQLdDijx4z2IqqKLKD0Q/PzCFQLpFuk3konY0WgqbTy"></script>
<script src="https://cdn.jsdelivr.net/npm/htmx.org@4.0.2/dist/ext/hx-csp.min.js" crossorigin="anonymous" integrity="sha384-l1UlMMjlxqJ9heYFHycJZCe5JK5ercIbf4mufiyK4B5B/8Hk3xk05wPOiWNv2OUX"></script>`
	const footer = `<div class="leaflet-container" id="css-probe"></div><button id="probe" hx-on:click="document.body.dataset.tested='yes'">Check HTMX</button>`
	_, err = f.db.Exec(`INSERT INTO page_snippets(page_id,head,footer,version) SELECT id,'<script>window.siteProbe += "-page"</script>','',1 FROM pages`)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(w, withUser(r, f.admin))
	}))
	t.Cleanup(server.Close)
	browser := openAdminChrome(t, cli, "snippets", server.URL+"/admin/snippets")
	browser(t, "run-code", fmt.Sprintf(`async page => {
		const errors = [];
		page.context().on("requestfailed", r => errors.push(r.url() + " " + r.failure()?.errorText));
		page.context().on("console", msg => { if (msg.type()==="error") errors.push(msg.text()); });
		const check = async tab => {
			await tab.waitForLoadState("load");
			const state = await tab.evaluate(() => ({
				script: window.siteProbe, htmx: window.htmx?.version, safe: window.htmx?.config.safeEval,
				css: getComputedStyle(document.querySelector("#css-probe") || document.body).overflow,
				nonce: document.querySelector("#probe")?.getAttribute("hx-nonce"),
				scriptNonce: document.querySelector("script[integrity]")?.nonce
			}));
			if (state.script !== "site-page" || !state.htmx || !state.safe || state.css !== "hidden" ||
				!state.nonce || state.nonce !== state.scriptNonce || state.nonce === "replace-me")
				throw Error(tab.url() + " " + JSON.stringify({state,errors}));
			await tab.locator("#probe").click();
			if (!await tab.evaluate(() => document.body.dataset.tested === "yes"))
				throw Error("HTMX expression failed " + JSON.stringify({state,errors}));
			return state.nonce;
		};
		const oversized = "я".repeat(32769);
		await page.locator("#snippet-head").fill(oversized);
		await page.locator('form[action="/admin/snippets"] button[type=submit]').click();
		await page.locator('#snippet-head[aria-invalid="true"]').waitFor();
		if (await page.locator("#snippet-head").inputValue() !== oversized ||
			!await page.getByText(/Shorten the highlighted/).isVisible())
			throw Error("oversized field was lost or error was hidden");
		await page.locator("#snippet-head").fill(%q);
		await page.locator("#snippet-footer").fill(%q);
		await page.locator('form[action="/admin/snippets"] button[type=submit]').click();
		await page.waitForLoadState("load");
		if (await page.evaluate(() => !!window.siteProbe) || await page.locator("#snippet-head").inputValue() !== %q)
			throw Error("admin code did not round-trip safely");
		await page.goto(%q);
		const first = await check(page);
		await page.goto(%q);
		const [tab] = await Promise.all([page.context().waitForEvent("page"), page.locator('form[action$="/preview-with-snippets"] button').click()]);
		const second = await check(tab);
		if (first === second || !await tab.getByText(/trusted code/).count()) throw Error("preview nonce or warning");
		await page.goto(%q);
		if (await page.evaluate(() => !!window.siteProbe || !!document.querySelector("#probe"))) throw Error("ordinary preview includes snippets");
		return 'oCMS browser step passed';
	}`, head, footer, head, server.URL+"/example", fmt.Sprintf("%s/admin/pages/%d", server.URL, draft.ID), fmt.Sprintf("%s/preview/pages/%d/revisions/1", server.URL, draft.ID)))
}
