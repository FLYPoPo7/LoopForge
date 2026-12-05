import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';
const require=createRequire(new URL('../../chatbot/package.json',import.meta.url));
const {JSDOM}=require('jsdom');
const code=readFileSync(new URL('../../web/app/codeup-merge.js',import.meta.url),'utf8');
const adapter=readFileSync(new URL('../../web/app/codeup-delivery.js',import.meta.url),'utf8');
const mr={project:'codeup:codeup.aliyun.com/org/repo',iid:7,url:'https://codeup.aliyun.com/org/repo/change/7'};
const review={repositoryId:21,iid:7,url:mr.url,sourceBranch:'feature/fix',targetBranch:'main',sourceCommit:'a'.repeat(40),targetCommit:'b'.repeat(40),title:'Fix',description:'Changes',state:'opened',conflictStatus:'NO_CONFLICT',requirementsPassed:true,canMerge:true,supportsFFOnly:true,changesAvailable:true,diffs:[{newPath:'a.txt',oldPath:'a.txt',diff:'+hello'}],commits:[{id:'a'.repeat(40),title:'fix'}]};
const tick=()=>new Promise(resolve=>setTimeout(resolve,0));
function harness(){
 const dom=new JSDOM('<!doctype html><body></body>',{runScripts:'outside-only',url:'https://loopforge.example.invalid'}),w=dom.window;
 const requests=[],toasts=[];let confirmation=true,post=async()=>({review:{...review,state:'merged',canMerge:false},merged:true,deliverySynced:true,message:'MR 已合入',issue:{id:'i',status:'done'}}),get=async()=>({review:structuredClone(review),repositoryName:'repo',actorId:2});
 Object.assign(w,{lfT:(zh,en)=>zh,escapeHTML:v=>String(v??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;').replaceAll("'",'&#39;'),deliveryMRList:i=>i.deliveryMrs||[],state:{data:{issues:[{id:'i',canEdit:true,status:'in_review'}]},issueDetailData:{issue:{id:'i',canEdit:true,status:'in_review'}}},toast:(...args)=>toasts.push(args),afConfirm:async()=>confirmation,renderIssues:()=>{},renderIssueDetailTab:()=>{},api:async(path,options)=>{requests.push({path,options});return options?.method==='POST'?post(JSON.parse(options.body)):get()}});
 w.HTMLDialogElement.prototype.showModal=function(){this.setAttribute('open','')};
 w.HTMLDialogElement.prototype.close=function(){this.removeAttribute('open');this.dispatchEvent(new w.Event('close'))};
 w.eval(adapter);w.eval(code);
 const q=s=>w.document.querySelector(s);
 return {w,requests,toasts,q,close:()=>dom.window.close(),open:()=>w.LoopForgeCodeupMerge.open('i',0),confirm:v=>{confirmation=v},post:fn=>{post=fn},get:fn=>{get=fn},ack:()=>{q('[data-codeup-merge-ack]').checked=true;q('[data-codeup-merge-ack]').dispatchEvent(new w.Event('change',{bubbles:true}))},merge:async()=>{q('[data-codeup-submit]').click();await tick();await tick()}};
}
test('review is read-only; merge requires checkbox and shared confirmation; updates existing issue',async()=>{
 const h=harness();try{await h.open();assert.equal(h.requests.length,1);assert.equal(h.q('[data-codeup-submit]').disabled,true);
 h.ack();assert.equal(h.q('[data-codeup-submit]').disabled,false);await h.merge();
 const writes=h.requests.filter(x=>x.options?.method==='POST');assert.equal(writes.length,1);
 const body=JSON.parse(writes[0].options.body);assert.equal(body.actorId,2);assert.equal(body.confirmed,true);assert.equal(body.expected.sourceCommit,review.sourceCommit);assert.equal(body.expected.targetCommit,review.targetCommit);
 assert.equal(h.w.state.data.issues[0].status,'done');assert.equal(h.w.state.data.issues[0].canEdit,true);assert.equal(h.w.state.issueDetailData.issue.canEdit,true);assert.equal(h.q('[data-codeup-submit]').disabled,true);
 }finally{h.close()}
});
test('cancel confirmation issues no merge and requires checking again',async()=>{
 const h=harness();try{await h.open();h.confirm(false);h.ack();await h.merge();assert.equal(h.requests.length,1);assert.equal(h.q('[data-codeup-merge-ack]').checked,false);assert.equal(h.q('[data-codeup-submit]').disabled,true);assert.ok(h.q('dialog[open]'))}finally{h.close()}
});
test('busy merge prevents duplicate writes and Escape, close, refresh',async()=>{
 const h=harness();try{let finish;h.post(()=>new Promise(r=>{finish=r}));await h.open();h.ack();await h.merge();await h.merge();assert.equal(h.requests.filter(x=>x.options).length,1);assert.equal(h.q('[data-codeup-close]').disabled,true);assert.equal(h.q('[data-codeup-refresh]').disabled,true);
 const e=new h.w.Event('cancel',{cancelable:true});h.q('dialog').dispatchEvent(e);assert.equal(e.defaultPrevented,true);finish({review:{...review,canMerge:false},merged:false,message:'待确认'});await tick();assert.equal(h.q('[data-codeup-submit]').disabled,true);
 }finally{h.close()}
});
for(const result of ['network','permission','pending','local-sync'])test(`uncertain ${result} never enables an immediate retry or invents completion`,async()=>{
 const h=harness();try{await h.open();h.ack();h.post(async()=>{if(result==='network'||result==='permission')throw Error('结果未确认');return {review:{...review,canMerge:false},merged:result==='local-sync',deliverySynced:false,message:result==='local-sync'?'远端已合入，交付等待同步':'远端结果待确认'}});await h.merge();assert.equal(h.q('[data-codeup-submit]').disabled,true);assert.equal(h.w.state.data.issues[0].status,'in_review');assert.ok(h.q('[role="status"]').textContent);await h.merge();assert.equal(h.requests.filter(x=>x.options).length,1)}finally{h.close()}
});
test('remote text is escaped in descriptions, paths, commits and diffs',()=>{
 const h=harness();try{const payload='<img src=x onerror=alert(1)>';h.w.document.body.innerHTML=h.w.LoopForgeCodeupMerge.reviewHTML({...review,title:payload,description:payload,sourceBranch:payload,diffs:[{newPath:payload,diff:payload}],commits:[{id:review.sourceCommit,title:payload}]});assert.equal(h.q('img'),null);assert.match(h.w.document.body.textContent,/<img/);assert.equal(h.q('[title]'),null)}finally{h.close()}
});
test('Codeup button uses exact MR index; other providers retain existing entry',()=>{
 const h=harness();try{const issue={id:'i',deliveryMrs:[{...mr,project:'codeup:codeup.aliyun.com/other/repo',url:'https://codeup.aliyun.com/other/repo/change/7'},mr]};const html=h.w.LoopForgeCodeupMerge.button(issue,mr);h.w.document.body.innerHTML=html;assert.equal(h.q('button').dataset.codeupReviewIndex,'1');assert.equal(h.w.LoopForgeCodeupMerge.button(issue,{project:'github:org/repo',url:'https://github.com/org/repo/pull/7',iid:7}),'')}finally{h.close()}
});
test('a delayed preview cannot overwrite a replacement modal',async()=>{
 const h=harness();try{let finish;h.get(()=>new Promise(r=>{finish=r}));const first=h.open();h.get(async()=>({review:{...review,title:'Second'},actorId:2}));await h.open();finish({review:{...review,title:'Old'},actorId:2});await first;assert.equal(h.q('h2').textContent,'Second');assert.equal(h.w.document.querySelectorAll('dialog').length,1)}finally{h.close()}
});
test('closed and merged MR have no merge controls',()=>{
 const h=harness();try{for(const state of ['closed','merged']){h.w.document.body.innerHTML=h.w.LoopForgeCodeupMerge.reviewHTML({...review,state,canMerge:false,changesAvailable:false});assert.equal(h.q('[data-codeup-merge-ack]'),null);assert.equal(h.q('[data-codeup-merge-type]'),null)}}finally{h.close()}
});

test('MR review assets are wired before dependent views and preserve stylesheet ordering',()=>{
 const index=readFileSync(new URL('../../web/index.html',import.meta.url),'utf8');
 assert.ok(index.includes('href="/app/codeup-merge.css"'));
 assert.ok(index.indexOf('/app/harness-ui.css')<index.indexOf('/app/codeup-merge.css'));
 assert.ok(index.indexOf('/app/codeup-merge.css')<index.indexOf('/app/issues-list.css'));
 assert.ok(index.indexOf('/app/codeup-merge.js')<index.indexOf('/app/issue-drawer.js'));
});

test('repeated activation while the confirmation is pending submits only once',async()=>{
 const h=harness();try{
  let grant;h.confirm(new Promise(resolve=>{grant=resolve}));await h.open();h.ack();
  const button=h.q('[data-codeup-submit]');button.click();button.click();await tick();
  assert.equal(h.requests.filter(x=>x.options?.method==='POST').length,0);
  grant(true);await tick();await tick();
  assert.equal(h.requests.filter(x=>x.options?.method==='POST').length,1);
 }finally{h.close()}
});

test('English MR review uses shared translation and protects remote data',async()=>{
 const h=harness();try{
  h.w.lfT=(zh,en)=>en;
  h.get(async()=>({review:{...review,title:'默认',description:'保存',sourceBranch:'工作台',commits:[{id:review.sourceCommit,title:'取消'}],diffs:[{newPath:'保存',diff:'+默认'}]},repositoryName:'默认',actorId:2}));
  await h.open();
  assert.equal(h.q('dialog').hasAttribute('data-i18n-skip'),true);
  assert.equal(h.q('h2').textContent,'默认');
  assert.equal(h.q('[data-codeup-submit]').textContent,'Merge MR');
  assert.match(h.q('.codeup-merge-body').textContent,/Changed files \(1\)/);
  assert.match(h.q('.codeup-merge-body').textContent,/Codeup requirements passed/);
  assert.match(h.w.LoopForgeCodeupMerge.button({id:'i'},mr,0),/data-i18n-skip.*Review MR/);
 }finally{h.close()}
});
test('Escape in MR review does not reach the underlying drawer shortcut',async()=>{
 const h=harness();try{
  await h.open();let backgroundEscapes=0;
  h.w.document.addEventListener('keydown',e=>{if(e.key==='Escape')backgroundEscapes++});
  h.q('[data-codeup-close]').dispatchEvent(new h.w.KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}));
  assert.equal(backgroundEscapes,0);
 }finally{h.close()}
});

test('generic upstream service errors still tell the user to refresh before retrying',async()=>{
 const h=harness();try{
  h.w.lfT=(zh,en)=>en;await h.open();h.ack();h.post(async()=>{throw Error('The required service is unavailable. Try again in a moment.')});
  await h.merge();assert.equal(h.q('[data-codeup-submit]').disabled,true);
  assert.match(h.q('[role="status"]').textContent,/^Merge result unconfirmed\. Refresh first\./);
 }finally{h.close()}
});
