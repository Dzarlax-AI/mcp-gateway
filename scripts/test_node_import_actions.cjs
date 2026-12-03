// Exercise the real node-import script with a synthetic DOM: preview runs in
// place, the typed token never leaves the form, and any edit disables Apply.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

class Node {
 constructor(name = ''){this.name=name;this.value='';this.disabled=false;this.children=[];this.listeners={};this.removed=false;this.before_=[];}
 addEventListener(type, cb){this.listeners[type]=cb;}
 getAttribute(n){return n==='action'?'/gateway/admin/nodes/import/preview':null;}
 replaceChildren(...nodes){this.children=nodes;}
 before(n){this.before_.push(n);} remove(){this.removed=true;} setAttribute(k,v){this[k]=v;}
}

async function run(){
 const root=new Node(), form=new Node(), apply=new Node(), preview=new Node(), result=new Node();
 const hash=new Node('plan_hash'), revision=new Node('revision'), token=new Node('token');
 token.value='synthetic-node-token-0123456789'; revision.value='1'; apply.disabled=true;
 const confirmBox=new Node('confirm_identity');
 root.querySelector=s=>({'[data-node-form]':form,'[data-node-apply]':apply,'[data-node-result]':result,'[data-node-preview]':preview,'[data-node-error]':root.err||null})[s]??null;
 form.querySelector=s=>({'input[name="plan_hash"]':hash,'input[name="revision"]':revision})[s];
 const calls=[]; let reply, gate=null;
 const sandbox={
  document:{querySelector:()=>root,importNode:n=>n,createElement:t=>{const n=new Node(t);n.dataset={};return n;}},
  FormData:class{constructor(){}},
  URLSearchParams:class{constructor(){this.p=new Map([['token',token.value],['confirm_identity','yes'],['host','mac.tailnet.test']]);} delete(k){this.p.delete(k);} toString(){return [...this.p].map(([k,v])=>k+'='+v).join('&');}},
  DOMParser:class{parseFromString(){return reply;}},
  fetch:async(url,opts)=>{calls.push({url,opts});if(reply instanceof Error)throw reply;if(gate)await gate;return {ok:reply.ok,text:async()=>'<html>'};},
 };
 vm.runInNewContext(fs.readFileSync('internal/admin/node_import.js','utf8'),sandbox);
 assert.ok(preview.listeners.click&&form.listeners.input);

 // Successful preview: result replaced, hash and revision adopted, Apply enabled.
 const planNode={tag:'plan'};
 const fresh=new Node(); fresh.childNodes=[planNode];
 const newHash=new Node(); newHash.value='h'.repeat(8); const newRev=new Node(); newRev.value='5';
 const docOK={ok:true,querySelector:s=>({'[data-node-result]':fresh,'input[name="plan_hash"]':newHash,'input[name="revision"]':newRev})[s]??null};
 reply=docOK;
 let prevented=false;
 await preview.listeners.click({preventDefault(){prevented=true;}});
 assert.ok(prevented);
 assert.equal(calls.length,1);
 assert.equal(calls[0].url,'/gateway/admin/nodes/import/preview');
 assert.equal(calls[0].opts.method,'POST');
 assert.equal(calls[0].opts.redirect,'error');
 assert.equal(calls[0].opts.headers.Accept,'text/html');
 assert.ok(!String(calls[0].opts.body).includes('confirm_identity'), 'stale confirmation must not be sent with a preview');
 assert.deepEqual(result.children,[planNode]);
 assert.equal(hash.value,'hhhhhhhh'); assert.equal(revision.value,'5'); assert.equal(apply.disabled,false);

 // Editing any field invalidates the preview; the confirmation box does not.
 form.listeners.input({target:{name:'confirm_identity'}}); assert.equal(apply.disabled,false);
 form.listeners.input({target:{name:'pin'}}); assert.equal(apply.disabled,true); assert.equal(hash.value,'');

 // Server-side rejection: error shown, no plan, Apply stays disabled.
 const err=new Node(); const docBad={ok:false,querySelector:s=>({'[data-node-error]':err,'[data-node-result]':new Node(),'input[name="plan_hash"]':null,'input[name="revision"]':null})[s]??null};
 reply=docBad; apply.disabled=false; hash.value='stale';
 await preview.listeners.click({preventDefault(){}});
 assert.equal(result.children.length,0); assert.equal(hash.value,''); assert.equal(apply.disabled,true); assert.deepEqual(result.before_,[err]);

 // Network failure: fixed error in the alert area, token kept, Apply disabled.
 reply=new Error('offline'); hash.value='stale'; result.before_.length=0;
 await preview.listeners.click({preventDefault(){}});
 assert.equal(hash.value,''); assert.equal(apply.disabled,true); assert.equal(token.value,'synthetic-node-token-0123456789');
 assert.equal(result.before_.length,1); assert.equal(result.before_[0].textContent,'Preview failed; check the connection and retry.'); assert.equal(result.before_[0].role,'alert');
 assert.ok(!('data-token' in result.before_[0]));

 // An edit while a preview is in flight discards the late response.
 reply=docOK; hash.value=''; revision.value='1'; apply.disabled=true;
 let release; gate=new Promise(r=>{release=r;});
 const late=preview.listeners.click({preventDefault(){}});
 form.listeners.input({target:{name:'pin'}});
 release(); await late; gate=null;
 assert.equal(hash.value,''); assert.equal(revision.value,'1'); assert.equal(apply.disabled,true); assert.deepEqual(result.children,[]);
 // A late failure after an edit shows nothing either.
 reply=new Error('offline'); result.before_.length=0;
 let release2; gate=new Promise(r=>{release2=r;});
 // the rejection arrives after the edit, so it belongs to a stale generation
 const lateFail=preview.listeners.click({preventDefault(){}}); form.listeners.input({target:{name:'host'}}); release2(); await lateFail; gate=null;
 assert.equal(result.before_.length,0);

 // A second click while one runs sends nothing extra.
 reply=docOK; const before=calls.length;
 const first=preview.listeners.click({preventDefault(){}}); const second=preview.listeners.click({preventDefault(){}});
 await first; await second; assert.equal(calls.length,before+1);
 console.log('node import actions: in-place preview, token kept in form, edit invalidation, error and offline fail-closed, single flight passed');
}
run().catch(e=>{console.error(e);process.exitCode=1;});
