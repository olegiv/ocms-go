// Install before Klaro's deferred loader and before gtag can queue an event.
(function () {
    'use strict';

    const script = document.currentScript;
    const id = script.dataset.ga4;
    if (!/^G-[A-Z0-9]{4,20}$/.test(id)) return;

    const config = window.klaroConfig;
    const service = config?.services?.find(s => s.name === 'google-analytics');
    const optIn = script.hasAttribute('data-opt-in');
    if (optIn && (!service || service.required)) return;

    window.dataLayer = window.dataLayer || [];
    if (typeof window.gtag !== 'function') {
        window.gtag = function () { window.dataLayer.push(arguments); };
    }

    let started = false;
    function start() {
        if (started) return;
        started = true;
        window.gtag('js', new Date());
        window.gtag('config', id);
        const tag = document.createElement('script');
        tag.async = true;
        tag.nonce = script.nonce;
        tag.src = 'https://www.googletagmanager.com/gtag/js?id=' + id;
        document.head.append(tag);
    }

    // Standalone tracking without a Klaro switch retains the normal GA4 loader.
    if (!service || service.required) {
        start();
        return;
    }

    function clearCookies() {
        // GA's automatic cookie domain can be a parent of the current host.
        // Only expire this stream and the common GA client cookie, at Path=/.
        const labels = location.hostname.split('.');
        const domains = [''];
        for (let i = 0; i < labels.length - 1; i++) {
            domains.push('; Domain=' + labels.slice(i).join('.'));
        }
        for (const name of ['_ga', '_ga_' + id.slice(2)]) {
            for (const domain of domains) {
                document.cookie = name + '=; Max-Age=0; Path=/; SameSite=Lax' + domain;
            }
        }
    }

    let notify = service.callback;
    if (optIn && !notify) {
        // Applications using the standalone loader may not render privacyHead.
        window.gtag('consent', 'default', {
            analytics_storage: 'denied', ad_storage: 'denied',
            ad_user_data: 'denied', ad_personalization: 'denied'
        });
        notify = allow => window.gtag('consent', 'update', {
            analytics_storage: allow ? 'granted' : 'denied'
        });
    }
    const disable = 'ga-disable-' + id;
    let granted = false;
    let revoked = false;
    function revoke() {
        revoked = true;
        window[disable] = true;
        clearCookies();
    }

    // gtag can flush an already serialized hit on a timer or during pagehide.
    // The disable flag affects new events but cannot recall that queue. Close
    // both transports for this stream for the rest of the document's lifetime.
    function blocked(input) {
        if (!granted && !revoked) return false;
        let url;
        try {
            url = new URL(typeof Request !== 'undefined' && input instanceof Request ? input.url : input, location.href);
        } catch {
            return false;
        }
        if (!/(^|\.)(google-analytics\.com|google\.com|googletagmanager\.com|doubleclick\.net|googlesyndication\.com)$/.test(url.hostname) ||
            url.searchParams.get('tid') !== id) return false;
        if (!revoked && savedRefusal()) revoke();
        return revoked;
    }

    const fetch = window.fetch;
    window.fetch = function (input, ...args) {
        if (blocked(input)) return Promise.resolve(new Response(null, {status: 204}));
        return fetch.call(window, input, ...args);
    };
    const beacon = navigator.sendBeacon;
    if (beacon) {
        navigator.sendBeacon = function (url, body) {
            return blocked(url) || beacon.call(navigator, url, body);
        };
    }

    // A second tab can withdraw consent while this one is in the background.
    function savedRefusal() {
        if (config.storageMethod !== 'cookie') return false;
        const key = config.storageName + '=';
        const pair = document.cookie.split('; ').find(part => part.startsWith(key));
        if (!pair) return false;
        try {
            return JSON.parse(decodeURIComponent(pair.slice(key.length)))[service.name] === false;
        } catch {
            return false;
        }
    }

    service.callback = function (consent, current) {
        const allow = consent === true;
        if (!allow && granted) revoke();
        if (allow && revoked) {
            // The old tag retains its client ID. Only a fresh document can
            // resume collection. Let Klaro finish persisting the new choice.
            setTimeout(() => location.reload(), 0);
            return;
        }
        granted = allow;
        if (notify) notify(allow, current);
        if (allow) start();
        else if (!revoked) clearCookies();
    };

    function refresh() {
        const manager = window.klaro?.getManager();
        if (manager) {
            manager.loadConsents();
            manager.applyConsents();
        }
    }
    window.addEventListener('pageshow', event => {
        if (event.persisted) refresh();
    });
    window.addEventListener('focus', () => {
        if (granted && savedRefusal()) refresh();
    });

    // Consent Mode initializes with the defaults rendered by privacyHead.
    // In opt-in mode the Google script itself must wait for permission.
    if (!optIn) start();
}());
