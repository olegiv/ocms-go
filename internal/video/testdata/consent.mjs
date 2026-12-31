import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { chromium } from 'playwright';

const loader = readFileSync('../../web/static/js/youtube-consent.js', 'utf8');
const klaro = readFileSync('../../web/static/vendor/klaro/klaro-no-css.js', 'utf8');
const origin = 'https://www.example.test';
const markup = process.argv[2];
const browser = await chromium.launch({ channel: 'chrome' });
try {
    for (const mobile of [false, true]) {
        const ctx = await browser.newContext({
            isMobile: mobile, hasTouch: mobile, serviceWorkers: 'block',
            viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 950 },
        });
        const requests = [];
        const errors = [];
        await ctx.route('**/*', route => {
            const url = new URL(route.request().url());
            if (url.origin !== origin) {
                requests.push(url.href);
                return route.fulfill({ contentType: 'text/html; charset=utf-8', body: 'Fixture player' });
            }
            if (url.pathname === '/loader.js' || url.pathname === '/klaro.js') {
                return route.fulfill({ contentType: 'text/javascript; charset=utf-8', body: url.pathname === '/loader.js' ? loader : klaro });
            }
            return route.fulfill({ contentType: 'text/html; charset=utf-8', body: `
                <html lang="${mobile ? 'ru' : 'en'}"><meta name="viewport" content="width=device-width">
                <script>window.klaroConfig = {
                    version: 1, acceptAll: true, hideDeclineAll: false, storageMethod: 'cookie', storageName: 'custom',
                    services: [{ name: 'google-analytics', purposes: ['analytics'] }]
                };</script>
                <script defer src="/loader.js"></script>
                <script defer src="/klaro.js"></script>
                <body>${url.pathname === '/' ? markup : ''}
                <span data-ocms-youtube="../bad"></span></body></html>` });
        });
        const page = await ctx.newPage();
        page.setDefaultTimeout(4000);
        page.on('pageerror', error => errors.push(error.message));
        const set = (tab, name, value) => tab.evaluate(([name, value]) => {
            const manager = window.klaro.getManager();
            manager.updateConsent(name, value);
            manager.saveAndApplyConsents();
        }, [name, value]);
        await page.goto(origin);
        const player = page.locator('iframe');
        const prompt = page.locator('[data-ocms-youtube] > button');
        await prompt.waitFor();
        await prompt.click();
        await page.locator('label[for="purpose-item-external-media"]').first().waitFor();
        await page.locator('.klaro .cm-btn-accept').first().click();
        await set(page, 'google-analytics', true);
        await page.reload();
        await prompt.waitFor();
        await page.evaluate(() => window.klaro.getManager().updateConsent('youtube', true));
        assert.deepEqual(requests, [], 'No requests on refusal, Analytics-only or pending consent');
        await set(page, 'youtube', true);
        await player.waitFor();
        await page.waitForLoadState('load');
        assert.equal(await player.count(), 1);
        assert.deepEqual(requests, ['https://www.youtube-nocookie.com/embed/Ab_12345-89']);
        await set(page, 'youtube', false);
        assert.equal(await player.count(), 0);
        await page.reload();
        await prompt.waitFor();
        assert.equal(requests.length, 1, 'Withdrawal must survive reload');
        await set(page, 'youtube', true);
        await player.waitFor();
        const other = await ctx.newPage();
        await other.goto(origin + '/settings');
        await set(other, 'youtube', false);
        await page.bringToFront();
        await prompt.waitFor();
        assert.equal(await player.count(), 0, 'Withdrawal in another tab removes the player');
        await page.reload();
        assert.equal(requests.length, 2);
        assert.deepEqual(errors, []);
        await ctx.close();
    }
} finally {
    await browser.close();
}
