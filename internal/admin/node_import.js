// Preview runs in place so the typed token stays in the form and is never echoed
// back by the server. Without JavaScript the form still works: the page is
// rendered by the server and the token is entered again before Apply.
(function () {
  'use strict';
  const root = document.querySelector('[data-node-import]');
  if (!root) return;
  const form = root.querySelector('[data-node-form]');
  const apply = root.querySelector('[data-node-apply]');
  if (!form || !apply) return;
  let busy = false;

  async function preview(event) {
    event.preventDefault();
    if (busy) return;
    busy = true;
    const result = root.querySelector('[data-node-result]');
    apply.disabled = true;
    try {
      const body = new URLSearchParams(new FormData(form));
      body.delete('confirm_identity');
      const response = await fetch(form.getAttribute('action'), {
        method: 'POST', body, credentials: 'same-origin', redirect: 'error', cache: 'no-store',
        headers: { 'Accept': 'text/html', 'Content-Type': 'application/x-www-form-urlencoded' }
      });
      const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
      const fresh = doc.querySelector('[data-node-result]');
      const hash = doc.querySelector('input[name="plan_hash"]');
      const revision = doc.querySelector('input[name="revision"]');
      const error = doc.querySelector('[data-node-error]');
      const old = root.querySelector('[data-node-error]');
      if (old) old.remove();
      if (error) result.before(document.importNode(error, true));
      if (!response.ok || !fresh || !hash || !revision) {
        result.replaceChildren();
        form.querySelector('input[name="plan_hash"]').value = '';
        return;
      }
      result.replaceChildren(...Array.from(fresh.childNodes).map(function (n) { return document.importNode(n, true); }));
      form.querySelector('input[name="plan_hash"]').value = hash.value;
      form.querySelector('input[name="revision"]').value = revision.value;
      apply.disabled = hash.value === '';
    } catch (e) {
      result.replaceChildren();
      form.querySelector('input[name="plan_hash"]').value = '';
    } finally {
      busy = false;
    }
  }

  const button = root.querySelector('[data-node-preview]');
  if (button) button.addEventListener('click', preview);
  // Any edit invalidates a shown preview.
  form.addEventListener('input', function (event) {
    if (event.target && event.target.name === 'confirm_identity') return;
    apply.disabled = true;
    form.querySelector('input[name="plan_hash"]').value = '';
  });
})();
