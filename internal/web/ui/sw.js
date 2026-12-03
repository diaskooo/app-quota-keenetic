'use strict';
// Service worker: makes the page installable and opens it offline with a "no connection" banner.
// While online it does not intercept anything: the page and the API (with its session cookie) go to the server as usual.
// The server replaces the version with a hash of the UI files: a new build → new worker → fresh cache.
const VERSION = '__AQ_VERSION__';
const CACHE = 'appquota-' + VERSION;
const SHELL = ['./', 'i18n.js', 'app.js', 'style.css', 'manifest.json', 'icon.svg', 'icon-192.png', 'icon-512.png',
  'fonts/roboto-latin-400-normal.woff2', 'fonts/roboto-cyrillic-400-normal.woff2',
  'fonts/roboto-latin-700-normal.woff2', 'fonts/roboto-cyrillic-700-normal.woff2'];

self.addEventListener('install', e => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(SHELL.map(u => new Request(u, { cache: 'reload' })))).then(() => self.skipWaiting()));
});

self.addEventListener('activate', e => {
  e.waitUntil(caches.keys()
    .then(keys => Promise.all(keys.filter(k => k.startsWith('appquota-') && k !== CACHE).map(k => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener('fetch', e => {
  const req = e.request;
  if (req.method !== 'GET' || self.navigator.onLine) return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin || url.pathname.startsWith('/api/')) return;
  e.respondWith(caches.open(CACHE).then(c =>
    c.match(req.mode === 'navigate' ? './' : req, { ignoreSearch: true }).then(hit => hit || fetch(req))));
});
