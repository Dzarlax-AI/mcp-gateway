(() => {
  'use strict';
  // Follows setup progress made on this page, in another tab or by a client.
  // Runs only while the first-run guide is on the page and unfinished.
  let guide = document.querySelector('[data-setup-guide]');
  if (!guide) return;
  let failures = 0;
  async function follow() {
    if (!document.hidden) {
      try {
        const response = await fetch(guide.dataset.base + '/admin/setup?page=' + encodeURIComponent(location.pathname), {credentials: 'same-origin', redirect: 'error', cache: 'no-store'});
        if (!response.ok) throw new Error('Unavailable');
        const next = new DOMParser().parseFromString(await response.text(), 'text/html').querySelector('[data-setup-guide]');
        if (!next) throw new Error('Unavailable');
        failures = 0;
        // Leave an unchanged guide alone: replacing it would drop keyboard focus.
        if (next.outerHTML !== guide.outerHTML) { guide.replaceWith(next); guide = next; }
        if (guide.dataset.complete === 'true') return;
      } catch { if (++failures === 5) return; } // signed out or stopped; a reload starts again
    }
    setTimeout(follow, 3000);
  }
  setTimeout(follow, 3000);
})();
