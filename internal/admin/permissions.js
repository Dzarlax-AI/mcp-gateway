(() => {
  'use strict';
  const form = document.querySelector('[data-permissions]');
  if (!form) return;
  const status = document.querySelector('[data-permission-status]');
  const button = form.querySelector('button[type="submit"]');
  let busy = false, uncertain = form.dataset?.uncertain === 'true', keyBusy = false;
  const workspace = document.querySelector('[data-client-workspace]');
  const policy = form.querySelector('[name="policy"]');
  const boxes = () => Array.from(form.querySelectorAll('input[name^="grant:"]'));
  // Skill boxes share dirty tracking and locking, but not the tool-only policy rules and counters.
  const skillBoxes = () => Array.from(form.querySelectorAll('input[name^="skill:"]'));
  const snapshot = () => new Map(boxes().concat(skillBoxes()).map(input => [input.name, input.checked]));
  let saved = snapshot(), savedPolicy = policy.value;
  let serverDraft = form.dataset?.draft === 'true', dirty = serverDraft;
  const publish = () => { if (workspace) window.dispatchEvent(new CustomEvent('gateway-permission-state', {detail:{busy, uncertain, dirty}})); };
  function update() {
    if (!workspace) return;
    dirty = serverDraft || policy.value !== savedPolicy || boxes().concat(skillBoxes()).some(input => input.checked !== saved.get(input.name));
    const locked = busy || uncertain || keyBusy, shared = policy.value === 'legacy_shared';
    policy.disabled = locked;
    boxes().forEach(input => { input.disabled = locked || shared; });
    skillBoxes().forEach(input => { input.disabled = locked; });
    form.querySelectorAll('[data-permission-group]').forEach(group => {
      const rows = Array.from(group.querySelectorAll('[data-permission-row]'));
      const visible = rows.filter(row => !row.hidden).map(row => row.querySelector('input[type="checkbox"]'));
      const all = rows.map(row => row.querySelector('input[type="checkbox"]'));
      const check = group.querySelector('[data-permission-group-select]');
      check.checked = visible.length > 0 && visible.every(input => input.checked);
      check.indeterminate = visible.some(input => input.checked) && !check.checked;
      check.disabled = locked || shared || !visible.length;
      group.querySelector('[data-group-grant-count]').textContent = all.filter(input => input.checked).length + '/' + all.length + ' configured';
    });
    form.querySelectorAll('[data-allow-visible],[data-deny-visible]').forEach(el => {el.disabled = locked || shared;});
    form.querySelector('[data-draft-count]').textContent = dirty ? 'Unsaved permission changes' : 'Saved permissions';
    button.disabled = locked;
    publish();
  }
  function filter() {
    const term = form.querySelector('#permission-search').value.toLocaleLowerCase().trim();
    form.querySelectorAll('[data-permission-group]').forEach(group => {
      const rows = Array.from(group.querySelectorAll('[data-permission-row]'));
      rows.forEach(row => {row.hidden = !row.dataset.search.toLocaleLowerCase().includes(term);});
      group.hidden = rows.every(row => row.hidden);
      if (term && !group.hidden) group.open = true;
    });
    update();
  }
  if (workspace) {
    const search = form.querySelector('#permission-search');
    search.addEventListener('input', filter);
    search.addEventListener('keydown', e => {if(e.key === 'Enter') e.preventDefault();});
    form.addEventListener('change', event => {
      if (busy || uncertain || keyBusy) return;
      if (event.target.matches('[data-permission-group-select]') && policy.value === 'restricted') {
        event.target.closest('[data-permission-group]').querySelectorAll('[data-permission-row]').forEach(row => {if(!row.hidden) row.querySelector('input[type="checkbox"]').checked = event.target.checked;});
      }
      update();
    });
    for (const [selector, checked] of [['[data-allow-visible]',true],['[data-deny-visible]',false]]) {
      form.querySelector(selector).addEventListener('click', () => {
        if (busy || uncertain || keyBusy || policy.value !== 'restricted') return;
        form.querySelectorAll('[data-permission-row]').forEach(row => {if(!row.hidden) row.querySelector('input[type="checkbox"]').checked = checked;}); update();
      });
    }
    window.addEventListener('gateway-key-state', event => {keyBusy = event.detail.busy; uncertain ||= event.detail.uncertain; update();});
    window.addEventListener('beforeunload', event => {if(dirty){event.preventDefault();event.returnValue='';}});
    update();
  }
  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (busy || uncertain || keyBusy) return;
    const body = new URLSearchParams(new FormData(form));
    busy = true; button.disabled = true; update(); status.textContent = 'Saving draft…';
    try {
      const response = await fetch(form.action, {method:'POST',headers:{Accept:'application/json','Content-Type':'application/x-www-form-urlencoded'},body,credentials:'same-origin',redirect:'error',cache:'no-store'});
      if (!response.ok) {
        if (response.status === 400) { status.textContent = 'Invalid permission selection. Your draft is preserved.'; return; }
        throw new Error('Unconfirmed');
      }
      const data = await response.json();
      if (!Number.isSafeInteger(data.revision) || data.revision <= 0 || !['disabled','ok','degraded'].includes(data.audit_status)) throw new Error('Unconfirmed');
      if (!data.rights || typeof data.rights !== 'object' || Array.isArray(data.rights)) throw new Error('Unconfirmed');
      boxes().forEach(input => {
        const allowed = data.rights[input.name];
        if (typeof allowed !== 'boolean') throw new Error('Unconfirmed');
        input.closest('tr').querySelector('[data-policy-cell]').textContent = allowed ? 'Allowed' : 'Denied';
      });
      const skills = skillBoxes();
      if (skills.length && (!data.skills || typeof data.skills !== 'object' || Array.isArray(data.skills))) throw new Error('Unconfirmed');
      skills.forEach(input => {
        const name = input.name.slice('skill:'.length);
        // The reply lists every granted skill, so an unchecked row may be missing: it was unpublished meanwhile.
        const allowed = !Object.hasOwn(data.skills, name) && !input.checked ? false : data.skills[name];
        if (typeof allowed !== 'boolean') throw new Error('Unconfirmed');
        input.closest('tr').querySelector('[data-policy-cell]').textContent = allowed ? 'Allowed' : 'Denied';
      });
      form.querySelector('[name="revision"]').value = data.revision;
      document.querySelector('[data-permission-revision]').textContent = data.revision;
      document.querySelector('[data-audit-status]').textContent = data.audit_status;
      status.textContent = data.audit_status === 'degraded' ? 'Permissions saved; audit unavailable. Reload saved state if needed.' : 'Permissions saved. Effective access updated.';
      // A legacy principal converted to restricted cannot be broadened back here.
      saved = snapshot(); savedPolicy = policy.value; serverDraft = false;
      if (workspace) {
        workspace.querySelectorAll('input[name=revision]').forEach(input => {input.value = data.revision;});
        workspace.querySelector('[data-key-revision]').textContent = data.revision;
        const configured = policy.value === 'restricted' ? boxes().filter(input => input.checked).length : 0;
        const effective = Object.values(data.rights).filter(Boolean).length;
        workspace.querySelector('[data-selected-access]').textContent = configured + ' configured · ' + effective + ' available';
        workspace.querySelector('[data-selected-policy]').textContent = policy.value === 'restricted' ? 'Restricted' : 'Shared access';
        const pending = policy.value === 'restricted' && configured === 0;
        const pendingStep = workspace.querySelector('[data-setup-pending]'), readyStep = workspace.querySelector('[data-setup-ready]');
        if (pendingStep && readyStep) { pendingStep.hidden = !pending; readyStep.hidden = pending; }
        const rail = workspace.querySelector('.client-link.active [data-client-access]');
        if (rail) rail.textContent = (policy.value === 'restricted' ? configured + ' configured' : 'Shared access') + ' · ' + effective + ' available';
        const chips = workspace.querySelector('.client-link.active [data-client-attention]');
        if (chips) {
          const missing = configured - effective;
          const label = policy.value !== 'restricted' ? '' : configured === 0 ? 'No tools' : missing > 0 ? missing + ' unavailable' : '';
          const chip = document.createElement('span'); chip.className = 'chip'; chip.dataset.attentionKind = configured === 0 ? 'no_tools' : 'unavailable'; chip.textContent = label;
          chips.replaceChildren(...(label ? [chip] : [])); chips.hidden = !label;
        }
      }
      if (policy.value === 'restricted') {
        policy.querySelectorAll('option[value="legacy_shared"]').forEach(option => option.remove());
        document.querySelector('[data-legacy-warning]')?.remove();
      }
    } catch {
      uncertain = true;
      status.textContent = 'Save could not be confirmed. Your draft is preserved. Reload saved permissions before retrying.';
    } finally { busy = false; button.disabled = uncertain; update(); }
  });
})();
