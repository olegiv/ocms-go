// This fixture runs offline. Capture the transports at tag load, then flush
// previously authorized hits after the visitor has withdrawn permission.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { chromium } from 'playwright';

const loader = readFileSync('../../web/static/js/ga4-consent.js', 'utf8');
const klaro = readFileSync('../../web/static/vendor/klaro/klaro-no-css.js', 'utf8');
const origin = 'https://www.example.test';
const id = 'G-TEST123456';
const hit = 'https://region1.google-analytics.com/g/collect?tid=' + id;
const browser = await chromium.launch({ channel: 'chrome' });
try {
    for (const optIn of [false, true]) {
        const context = await browser.newContext({ serviceWorkers: 'block' });
        const page = await context.newPage();
        page.setDefaultTimeout(5000);
        const errors = [];
        page.on('pageerror', error => errors.push(error.message));
        const hits = [];
        let loads = 0;
        await context.route('**/*', route => {
            const url = new URL(route.request().url());
            const js = body => route.fulfill({ contentType: 'text/javascript; charset=utf-8', body });
            if (url.origin === origin && url.pathname === '/') {
                return route.fulfill({ contentType: 'text/html', body: `
                    <script>
                    window.klaroConfig = {
                        version: 1, storageMethod: 'cookie', storageName: 'klaro',
                        services: [{ name: 'google-analytics', purposes: ['analytics'] }]
                    };
                    </script>
                    <script defer src="/klaro.js"></script>
                    <script nonce="fixture" src="/loader.js" data-ga4="${id}" ${optIn ? 'data-opt-in' : ''}></script>
                    <body></body>` });
            }
            if (url.pathname === '/loader.js') return js(loader);
            if (url.pathname === '/klaro.js') return js(klaro);
            if (url.pathname === '/gtag/js') {
                loads++;
                return js(`
                    window.tagNonce = document.currentScript.nonce;
                    const send = window.fetch;
                    const beacon = navigator.sendBeacon.bind(navigator);
                    window.flush = () => Promise.all([
                        send(new Request('${hit}&cid=old', {mode: 'no-cors'})),
                        beacon('${hit}&cid=old', 'event')
                    ]);`);
            }
            hits.push(url.hostname + url.pathname);
            return route.fulfill({ status: 204 });
        });
        await page.goto(origin);
        const choose = enabled => page.evaluate(allow => {
            const manager = window.klaro.getManager();
            manager.updateConsent('google-analytics', allow);
            manager.saveAndApplyConsents();
        }, enabled);
        assert.equal(loads, optIn ? 0 : 1);
        await choose(true);
        await page.waitForFunction(() => window.flush);
        assert.equal(await page.evaluate(() => window.tagNonce), 'fixture');
        await page.evaluate(() => window.flush());
        await page.waitForLoadState('networkidle');
        assert.equal(hits.length, 2, 'Authorized fetch and beacon reach the collector');
        await page.evaluate(() => {
            for (const suffix of ['', '; Domain=example.test']) {
                document.cookie = '_ga=old; Path=/' + suffix;
                document.cookie = '_ga_TEST123456=old; Path=/' + suffix;
            }
            document.cookie = 'preferences=keep; Path=/';
        });
        await choose(false);
        assert.equal(await page.evaluate(id => window['ga-disable-' + id], id), true);
        assert.deepEqual((await context.cookies()).map(c => c.name).sort(), ['klaro', 'preferences']);
        await page.evaluate(async hit => {
            await window.flush();
            await fetch('/local');
            await fetch(hit.replace('region1.google-analytics.com', 'unrelated.test'), { mode: 'no-cors' });
            await fetch(hit.replace('TEST123456', 'ANOTHER123'), { mode: 'no-cors' });
        }, hit);
        await page.waitForLoadState('networkidle');
        assert.deepEqual(hits.slice(2), ['www.example.test/local', 'unrelated.test/g/collect', 'region1.google-analytics.com/g/collect']);
        await Promise.all([page.waitForEvent('load'), choose(true)]);
        await page.waitForFunction(() => window.flush);
        assert.equal(loads, 2, 'A new grant uses a new document');
        await page.evaluate(() => document.cookie = '_ga=new; Path=/; Domain=example.test');
        const sibling = await context.newPage();
        await sibling.goto(origin);
        await sibling.evaluate(() => {
            const manager = window.klaro.getManager();
            manager.updateConsent('google-analytics', false);
            manager.saveAndApplyConsents();
        });
        await page.evaluate(() => window.flush());
        await page.waitForLoadState('networkidle');
        assert.equal(hits.length, 5, 'The background document honors withdrawal in a second tab');
        assert.deepEqual(errors, []);
        await context.close();
    }
} finally {
    await browser.close();
}
