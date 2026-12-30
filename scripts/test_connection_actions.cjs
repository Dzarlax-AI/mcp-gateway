// Exercise the real script's failure boundaries using isolated synthetic keys.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
class Node {
 constructor(tag=''){this.tag=tag;this.value='';this.textContent='';this.dataset={};this.hidden=false;this.disabled=false;this.children=[];this.listeners={};}
 append(...nodes){this.children.push(...nodes);} replaceChildren(...nodes){this.children=nodes;}
 addEventListener(name,cb){this.listeners[name]=cb;} removeAttribute(name){this.removedAttribute=name;}
 focus(){this.focused=true;} select(){this.selected=true;}
}
async function run(){
 const page=new Node();page.dataset.base='/gateway';
 const keyCount=new Node();
 const status=new Node(),refresh=new Node(),issued=new Node(),secret=new Node(),dismiss=new Node(),list=new Node(),revText=new Node();
 issued.hidden=true;refresh.hidden=true;revText.textContent='1';
 const csrf=new Node();csrf.value='synthetic-csrf';const revision=new Node();revision.value='1';const name=new Node();name.value='Pending draft';
 const submit=new Node('button'),form=new Node('form');form.action='/gateway/admin/connection/keys/create';
 form.matches=selector=>selector.includes('[data-key-create]');form.querySelector=selector=>selector.includes('revision')?revision:name;form.reset=()=>{name.value='';};
 const copyTarget=new Node();copyTarget.value='synthetic-copy-text';
 const nodes={'input[name="csrf"]':csrf,'[data-key-status]':status,'[data-keys-refresh]':refresh,'[data-issued]':issued,'#issued-key':secret,'[data-dismiss]':dismiss,'[data-key-revision]':revText,'[data-key-create]':form,'[data-key-create] input[name="revision"]':revision,'[data-key-count]':keyCount,'[data-key-list]':list};
 page.querySelector=selector=>{assert.ok(nodes[selector],selector);return nodes[selector];};page.querySelectorAll=()=>[submit];
 const window=new Node(),responses=[],calls=[],timers=new Map();let timerID=0,copyDenied=true,clipboard='';
 const document={querySelector:()=>page,getElementById:()=>copyTarget,createElement:tag=>new Node(tag),createTextNode:text=>({textContent:text}),createDocumentFragment:()=>new Node()};
 const sandbox={document,window,navigator:{clipboard:{writeText:async text=>{if(copyDenied)throw Error('Denied');clipboard=text;}}},URLSearchParams,encodeURIComponent,
 setTimeout:(cb,ms)=>{assert.equal(ms,60000);timers.set(++timerID,cb);return timerID;},clearTimeout:id=>timers.delete(id),
 FormData:class{*[Symbol.iterator](){yield ['csrf',csrf.value];yield ['revision',revision.value];yield ['name',name.value];}},
 fetch:async(url,options)=>{calls.push({url,method:options.method||'GET'});const r=responses.shift();if(r instanceof Error)throw r;if(typeof r==='function')return r();assert.ok(r,'Unexpected retry');return r;}};
 vm.runInNewContext(fs.readFileSync('internal/admin/connection.js','utf8'),sandbox);
 const response=data=>({ok:true,status:200,json:async()=>data});const submitForm=()=>page.listeners.submit({target:form,preventDefault(){}});
 responses.push(new Error('Lost POST response'));await submitForm();assert.equal(calls.length,1);assert.equal(submit.disabled,true);assert.equal(name.value,'Pending draft');
 await submitForm();assert.equal(calls.length,1);responses.push(new Error('Offline'));await refresh.listeners.click();assert.equal(submit.disabled,true);
 responses.push(response({revision:2,keys:[]}));await refresh.listeners.click();assert.equal(submit.disabled,false);assert.equal(name.value,'Pending draft');assert.equal(keyCount.textContent,'0');
 const token='mgw_'+'a'.repeat(43);const key={id:'key_test',name:'Laptop',managed:true,recoverable:true,prefix:'mgw_aaaaaaaa',created_at:'2026-10-12T12:00:00Z'};
 responses.push(response({revision:3,keys:[key]}));await submitForm();assert.equal(issued.hidden,true);assert.equal(secret.value,'');assert.equal(name.value,'');assert.equal(keyCount.textContent,'1');
 const revealForm=new Node();revealForm.matches=selector=>selector.includes('[data-key-reveal]');revealForm.querySelector=()=>({dataset:{revealId:'key_test'}});
 const reveal=()=>page.listeners.submit({target:revealForm,preventDefault(){}});
 for(let i=0;i<2;i++){responses.push(response({id:'key_test',token}));await reveal();assert.equal(secret.value,token);assert.equal(issued.hidden,false);dismiss.listeners.click();assert.equal(secret.value,'');}
 responses.push(response({id:'key_test',token}));await reveal();assert.equal(timers.size,1);[...timers.values()][0]();assert.equal(secret.value,'');assert.equal(issued.hidden,true);
 const copy=()=>page.listeners.click({target:{closest:selector=>selector==='[data-copy-key]'?{dataset:{copyKey:'key_test'}}:null}});
 responses.push(response({id:'key_test',token}));await copy();assert.equal(secret.value,token);assert.equal(secret.selected,true);assert.match(status.textContent,/not completed/);dismiss.listeners.click();
 copyDenied=false;responses.push(response({id:'key_test',token}));await copy();assert.equal(clipboard,token);assert.equal(issued.hidden,true);assert.equal(secret.value,'');assert.equal(status.textContent,'Copied.');
 // Navigation while a reveal is pending must prevent a late response restoring it.
 let finish;responses.push(()=>new Promise(resolve=>{finish=resolve;}));const pending=reveal();window.listeners.pagehide();finish(response({id:'key_test',token}));await pending;assert.equal(secret.value,'');assert.equal(issued.hidden,true);
 responses.push(response({id:'wrong_id',token}));await reveal();assert.equal(secret.value,'');
 responses.push({ok:false,status:409});await reveal();assert.equal(submit.disabled,true);const before=calls.length;await reveal();assert.equal(calls.length,before);
 responses.push(response({revision:4,keys:[]}));await refresh.listeners.click();assert.equal(submit.disabled,false);
 // A malformed creation response cannot unexpectedly populate the secret field.
 responses.push(response({revision:5,keys:[],token}));await submitForm();assert.equal(submit.disabled,true);assert.equal(secret.value,'');
 window.listeners.pageshow({persisted:true});assert.equal(secret.value,'');
 console.log('connection actions: hidden creation, repeat reveal, timer/hide/navigation, copy success/fallback, stale/lost response and refresh passed');
}
run().then(verifyWorkspaceRevision).catch(error=>{console.error(error);process.exitCode=1;});

async function verifyWorkspaceRevision() {
 const page=new Node();page.dataset={base:'/gateway',clientWorkspace:'true'};
 const status=new Node(),refresh=new Node(),issued=new Node(),secret=new Node(),dismiss=new Node(),revText=new Node(),csrf=new Node(),search=new Node(),note=new Node();
 issued.hidden=true;revText.textContent='7';csrf.value='synthetic-csrf';
 const buttons=[new Node('button')];
 const nodes={'input[name="csrf"]':csrf,'[data-key-status]':status,'[data-keys-refresh]':refresh,'[data-issued]':issued,'#issued-key':secret,'[data-dismiss]':dismiss,'[data-key-revision]':revText,'#client-search':search,'[data-key-lock-note]':note};
 page.querySelector=s=>{assert.ok(nodes[s],s);return nodes[s];};page.querySelectorAll=()=>buttons;
 const window=new Node();window.dispatchEvent=()=>{};const calls=[],opened=[];let timer=0,reply;
 const token='mgw_'+'w'.repeat(43);
 vm.runInNewContext(fs.readFileSync('internal/admin/connection.js','utf8'),{document:{querySelector:()=>page},window,CustomEvent:class{constructor(type,options){this.type=type;this.detail=options.detail;}},URLSearchParams,encodeURIComponent,
 setTimeout:()=>++timer,clearTimeout:()=>{},FormData:class{*[Symbol.iterator](){yield['revision','8'];yield['name','Desk'];}},location:{assign:url=>opened.push(url)},fetch:async(url,options)=>{calls.push({url,...options});return reply||{ok:true,json:async()=>({id:'key_workspace',token})};}});
 const revealForm=new Node();revealForm.matches=s=>s.includes('[data-key-reveal]');revealForm.querySelector=()=>({dataset:{revealId:'key_workspace'}});
 const reveal=()=>page.listeners.submit({target:revealForm,preventDefault(){}});
 revText.textContent='8';window.listeners['gateway-permission-state']({detail:{busy:false,dirty:false,uncertain:false}});
 await reveal();assert.equal(calls.length,1);assert.equal(calls[0].body.get('revision'),'8');assert.equal(secret.value,token);dismiss.listeners.click();
 window.listeners['gateway-permission-state']({detail:{busy:false,dirty:true,uncertain:false}});await reveal();assert.equal(calls.length,1);assert.ok(buttons.every(b=>b.disabled));
 window.listeners['gateway-permission-state']({detail:{busy:false,dirty:false,uncertain:true}});await reveal();assert.equal(calls.length,1);
 // Rename follows the same guards and reopens the same client.
 const renameForm=new Node();renameForm.dataset.keyId='key_workspace';renameForm.action='/gateway/admin/connection/keys/key_workspace/rename';renameForm.matches=s=>s.includes('[data-key-rename]');
 const rename=()=>page.listeners.submit({target:renameForm,preventDefault(){}});
 await rename();assert.equal(calls.length,1);
 window.listeners['gateway-permission-state']({detail:{busy:false,dirty:false,uncertain:false}});
 reply={ok:false,status:400,text:async()=>'Enter a different name.'};await rename();assert.equal(calls.length,2);assert.equal(status.textContent,'Enter a different name.');assert.equal(opened.length,0);
 const client=name=>({id:'key_workspace',name,managed:true,recoverable:true,prefix:'mgw_wwwwwwww',created_at:'2026-10-12T12:00:00Z'});
 reply={ok:true,json:async()=>({revision:9,keys:[client('Desk')]})};await rename();assert.equal(calls[2].url,renameForm.action);assert.equal(calls[2].body.get('name'),'Desk');assert.deepEqual(opened,['/gateway/admin/connection/permissions/key_workspace']);
 reply={ok:false,status:409};await rename();assert.equal(refresh.hidden,false);assert.ok(buttons.every(b=>b.disabled));await rename();assert.equal(calls.length,4);
 console.log('client keys workspace: rename, post-permission revision, dirty draft and uncertain state guards passed');
}

// actions.js shows the server's message for failed checks (400/429/502) and falls back to its own text.
(async () => {
  const source = fs.readFileSync(require('node:path').join(__dirname, '../internal/admin/actions.js'), 'utf8');
  const run = async (status, body) => {
    const listeners = {};
    const statusNode = {textContent: ''}, refreshNode = {hidden: true};
    const card = {querySelector: s => (s === '[data-action-status]' ? statusNode : refreshNode)};
    const button = {setAttribute() {}, removeAttribute() {}, focus() {}, disabled: false, hasAttribute: () => false};
    const form = {action: 'http://127.0.0.1/admin/servers/demo/check', matches: s => s === 'form[data-quick]', closest: () => card, querySelector: () => button};
    const context = {URL, URLSearchParams, FormData: function () { return []; }, Error, String, Boolean, Array, Number, Promise,
      document: {currentScript: {src: 'http://127.0.0.1/admin/actions.js'}, addEventListener: (n, f) => { listeners[n] = f; }, querySelectorAll: () => [], activeElement: null, body: {}},
      fetch: async () => ({ok: false, status, text: async () => body})};
    vm.runInNewContext(source, context);
    await listeners.submit({target: form, preventDefault() {}});
    return statusNode.textContent;
  };
  assert.equal(await run(502, 'Connection check failed on internal route traefik. No tools were invoked.\n'), 'Connection check failed on internal route traefik. No tools were invoked.');
  assert.equal(await run(502, ''), 'Connection check failed. Verify the endpoint and authentication.');
  assert.equal(await run(409, 'Registry changed. Reload before saving.'), 'Registry changed. Refresh state before trying again.');
  console.log('actions.js: server failure message shown for 400/429/502, fallback text otherwise');
})().catch(e => { console.error(e); process.exitCode = 1; });

// workspace.js: only the gateway's own marker keeps the page editable after a 502.
(async () => {
  const source = fs.readFileSync(require('node:path').join(__dirname, '../internal/admin/workspace.js'), 'utf8');
  const run = async (status, marker) => {
    const node = () => ({textContent: '', hidden: true, disabled: false, dataset: {}, listeners: {}, classes: new Set(),
      classList: {add() {}, remove() {}}, addEventListener(n, f) { this.listeners[n] = f; }, matches: () => false, querySelector: () => null, querySelectorAll: () => []});
    const statusNode = node(), refresh = node(), result = node(), save = node(), listeners = {};
    result.classList = {add: c => result.classes.add(c), remove: c => result.classes.delete(c)};
    const found = {'[data-status]': statusNode, '[data-refresh]': refresh, '[data-check-result]': result};
    const document = {body: {dataset: {base: '', server: 'demo', uncertain: 'false'}}, activeElement: null, querySelector: s => found[s] || null,
      querySelectorAll: s => (s.startsWith('form button') ? [save] : []), addEventListener: (n, f) => { listeners[n] = f; }};
    const posts = [];
    vm.runInNewContext(source, {document, window: node(), location: {href: 'http://127.0.0.1/admin/servers/demo', search: '', pathname: '/admin/servers/demo', hash: ''}, history: {replaceState() {}},
      URL, URLSearchParams, FormData: function () { return []; },
      fetch: async (url, options) => {
        if (options.method !== 'POST') return {ok: false, status: 500};
        posts.push(url);
        return {ok: false, status, headers: {get: n => (n === 'X-Gateway-Not-Saved' ? marker : null)}, text: async () => 'Connection check failed.'};
      }});
    const form = {id: '', action: 'http://127.0.0.1/admin/servers/demo/check', matches: s => s === '[data-quick]', closest: () => ({})};
    await listeners.submit({target: form, preventDefault() {}});
    return {locked: save.disabled, refresh: !refresh.hidden, top: result.hidden ? '' : result.textContent, error: result.classes.has('error'), status: statusNode.textContent, posts: posts.length};
  };
  assert.deepEqual(await run(502, 'true'), {locked: false, refresh: false, top: 'Connection check failed.', error: true, status: '', posts: 1});
  for (const [status, marker] of [[502, null], [409, 'true'], [503, 'true']]) {
    const r = await run(status, marker);
    assert.ok(r.locked && r.refresh && r.top === '' && r.status && r.posts === 1, `${status} ${marker}`);
  }
  console.log('workspace.js: confirmed failed check stays editable; proxy 502, conflict and 503 stay locked');
})().catch(e => { console.error(e); process.exitCode = 1; });

// workspace.js: a second save restarts the "Saved." timer.
(async () => {
  const node = () => ({textContent: '', hidden: true, disabled: false, dataset: {}, addEventListener() {}});
  const statusNode = node(), refresh = node(), listeners = {}, timers = new Map();
  let id = 0;
  const found = {'[data-status]': statusNode, '[data-refresh]': refresh};
  vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname, '../internal/admin/workspace.js'), 'utf8'), {
    document: {body: {dataset: {base: '', uncertain: 'false'}}, activeElement: null, querySelector: s => found[s] || null, querySelectorAll: () => [], addEventListener: (n, f) => { listeners[n] = f; }},
    window: node(), location: {href: 'http://127.0.0.1/admin/servers', search: '', pathname: '/admin/servers', hash: ''}, history: {replaceState() {}},
    URL, URLSearchParams, FormData: function () { return []; }, setTimeout: (f, ms) => { assert.equal(ms, 4000); timers.set(++id, f); return id; }, clearTimeout: n => timers.delete(n),
    fetch: async () => ({ok: true, status: 200, json: async () => ({revision: 2, servers: []})})});
  const save = () => listeners.submit({target: {id: '', action: 'http://127.0.0.1/admin/servers/demo/disable', matches: s => s === '[data-quick]'}, preventDefault() {}});
  await save(); await save();
  assert.equal(statusNode.textContent, 'Saved.'); assert.deepEqual([...timers.keys()], [2]);
  timers.get(2)(); assert.equal(statusNode.textContent, '');
  console.log('workspace.js: each save keeps its confirmation for the full time');
})().catch(e => { console.error(e); process.exitCode = 1; });

// setup.js: replaces the guide only when it changed, stops when complete or signed out.
(async () => {
  const guide = html => ({outerHTML: html, dataset: {base: '/gw', complete: String(html.includes('complete'))}, replaced: null, replaceWith(next) { this.replaced = next; }});
  const run = (first, replies) => {
    const timers = [], calls = [], state = {hidden: false};
    vm.runInNewContext(fs.readFileSync(require('node:path').join(__dirname, '../internal/admin/setup.js'), 'utf8'), {
      document: {get hidden() { return state.hidden; }, querySelector: () => first}, location: {pathname: '/gw/admin/servers'}, setTimeout: (f, ms) => { assert.equal(ms, 3000); timers.push(f); },
      DOMParser: class { parseFromString(text) { return {querySelector: () => text ? guide(text) : null}; } },
      fetch: async (url, options) => { calls.push(url); assert.equal(options.redirect, 'error'); const r = replies.shift(); if (r instanceof Error) throw r; return {ok: true, text: async () => r}; }});
    return {timers, calls, state, tick: async () => { await timers.shift()(); }};
  };
  let first = guide('step 1'), f = run(first, ['step 1', 'step 2', 'complete']);
  f.state.hidden = true; await f.tick(); assert.equal(f.calls.length, 0, 'a hidden page does not ask');
  f.state.hidden = false; await f.tick(); assert.equal(first.replaced, null, 'unchanged guide keeps focus'); assert.deepEqual(f.calls, ['/gw/admin/setup?page=%2Fgw%2Fadmin%2Fservers']);
  await f.tick(); assert.equal(first.replaced.outerHTML, 'step 2');
  await f.tick(); assert.equal(first.replaced.replaced.outerHTML, 'complete'); assert.equal(f.timers.length, 0, 'stops when complete');
  first = guide('step 1'); f = run(first, [new Error('redirect'), '', new Error('x'), new Error('x'), new Error('x')]);
  for (let i = 0; i < 5; i++) await f.tick();
  assert.equal(f.timers.length, 0, 'stops after repeated failures'); assert.equal(first.replaced, null);
  assert.equal(run(null, []).timers.length, 0);
  console.log('setup.js: follows progress, keeps an unchanged guide, stops when complete or signed out');
})().catch(e => { console.error(e); process.exitCode = 1; });
