// Deferred before Klaro. Never give the preload scanner a player or poster URL.
(() => {
    'use strict';

    const config = window.klaroConfig;
    if (config?.storageMethod !== 'cookie' || !Array.isArray(config.services)) return;
    const selector = '[data-ocms-youtube]';
    const key = config.storageName + '=';
    const name = 'youtube';

    function saved() {
        const cookie = document.cookie.split('; ').find(part => part.startsWith(key));
        if (!cookie) return;
        try {
            return JSON.parse(decodeURIComponent(cookie.slice(key.length)))[name];
        } catch {
            return undefined;
        }
    }

    // Keep the switch available on other pages once a choice has been saved.
    // Sites without video should not ask for an unused permission.
    let service = config.services.find(item => item.name === name);
    if (!service && !document.querySelector(selector) && saved() === undefined) return;
    if (!service) {
        service = { name, purposes: ['external-media'], required: false, default: false };
        config.services.push(service);
    }
    if (service.required || service.default || service.optOut) return;

    const ru = document.documentElement.lang.toLowerCase().startsWith('ru');
    const translations = config.translations ??= {};
    for (const [lang, title, description] of [
        ['en', 'External media', 'Allow YouTube to load videos. Google can receive your IP address, store data and record viewing activity.'],
        ['ru', 'Внешние медиа', 'Разрешить загрузку видео YouTube. Google может получать ваш IP-адрес, сохранять данные и регистрировать просмотры.'],
    ]) {
        const locale = translations[lang] ??= {};
        (locale.purposes ??= {})['external-media'] = { title };
        locale[name] = { title: 'YouTube', description };
    }

    function player(slot) {
        const { ocmsYoutube: id, start, list } = slot.dataset;
        const url = new URL('https://www.youtube-nocookie.com/embed/' + id);
        if (/^\d{1,9}$/.test(start || '')) url.searchParams.set('start', start);
        if (/^[\w-]{1,128}$/.test(list || '')) url.searchParams.set('list', list);
        const frame = document.createElement('iframe');
        frame.title = slot.dataset.title || 'YouTube';
        frame.allow = 'accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture; web-share';
        frame.referrerPolicy = 'strict-origin-when-cross-origin';
        frame.allowFullscreen = true;
        frame.src = url.href;
        return frame;
    }

    function prompt() {
        const button = document.createElement('button');
        button.type = 'button';
        button.textContent = ru ? 'YouTube · Настройки согласия' : 'YouTube · Privacy settings';
        button.addEventListener('click', () => window.klaro.show(window.klaroConfig, true));
        return button;
    }

    function render(allowed) {
        for (const slot of document.querySelectorAll(selector)) {
            if (!/^[\w-]{11}$/.test(slot.dataset.ocmsYoutube)) continue;
            if (slot.firstElementChild?.tagName === (allowed ? 'IFRAME' : 'BUTTON')) continue;
            slot.replaceChildren(allowed ? player(slot) : prompt());
        }
    }

    // A switch in an unsaved dialog is not permission. Recheck the cookie on
    // restored pages and after another tab changes the shared preference.
    let enabled = false;
    function refresh() {
        render(enabled && saved() === true);
    }
    const previous = service.callback;
    service.callback = (allow, current) => {
        enabled = allow === true;
        refresh();
        previous?.(allow, current);
    };
    document.addEventListener('DOMContentLoaded', refresh);
    window.addEventListener('pageshow', refresh);
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', refresh);
    window.cookieStore?.addEventListener('change', refresh);
})();
