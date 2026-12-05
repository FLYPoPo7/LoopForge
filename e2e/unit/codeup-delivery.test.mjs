import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';

const require=createRequire(new URL('../../chatbot/package.json',import.meta.url));
const { JSDOM }=require('jsdom');
const adapter=readFileSync(new URL('../../web/app/codeup-delivery.js',import.meta.url),'utf8');
const drawer=readFileSync(new URL('../../web/app/issue-drawer.js',import.meta.url),'utf8');
const cards=drawer.slice(drawer.indexOf('function conversationWorkspaceBranches('),drawer.indexOf('// 对话需求的阶段卡片'));
const index=readFileSync(new URL('../../web/index.html',import.meta.url),'utf8');
const mr={repositoryId:'app',repository:'app',project:'codeup:codeup.aliyun.com/org/app',iid:1,url:'https://codeup.aliyun.com/org/app/change/1',state:'opened',targetBranch:'main',sourceBranch:'feature/cu02-smoke'};

function harness(){
 const dom=new JSDOM('<!doctype html><body></body>',{runScripts:'outside-only',url:'https://loopforge.example.invalid'});
 const w=dom.window;
 Object.assign(w,{
  lfT:(zh,en)=>zh,
  state:{data:{runs:[]}},
  escapeHTML:value=>String(value??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;').replaceAll("'",'&#39;'),
  safeURL:raw=>{try{const u=new URL(raw);return ['http:','https:'].includes(u.protocol)?u.href:'#'}catch{return '#'}},
  deliveryMRList:issue=>issue.deliveryMrs||[],deliveryMRStateText:{opened:'待合入'},
 });
 w.eval(adapter);w.eval(cards+';globalThis.renderCards=conversationRepoCards;');
 return {w,close:()=>dom.window.close(),render:(item=mr,branches=[])=>{
  w.document.body.innerHTML=w.renderCards({id:'issue',status:'in_review',deliveryMrs:Array.isArray(item)?item:[item]},{requirement:{conversation:{branches}}});return w.document.body;
 }};
}

test('Codeup delivery uses verified source without a frozen checkout snapshot',()=>{
 const h=harness();try{
  const root=h.render();
  assert.equal(root.querySelectorAll('.conv-repo').length,1);
  assert.match(root.querySelector('.conv-repo-flow').textContent,/feature\/cu02-smoke.*main/);
  assert.equal(root.querySelector('.is-empty'),null);
  assert.equal(root.querySelector('.conv-repo-name').href,'https://codeup.aliyun.com/org/app');
  assert.match(root.querySelector('.conv-repo-name').title,/Codeup/);
  assert.doesNotMatch(root.querySelector('.conv-repo-name').textContent,/codeup:/);
  assert.equal(root.querySelector('.conv-repo-actions a').href,mr.url);
  assert.equal(root.querySelector('.conv-repo-flow a'),null);
  assert.doesNotMatch(root.innerHTML,/\/-\/tree\//);
 }finally{h.close()}
});

test('Codeup metadata joins an existing repository card and preserves recorded branch',()=>{
 const h=harness();try{
  const root=h.render(mr,[{repository:'app',webUrl:'https://codeup.aliyun.com/org/app',workBranch:'feature/recorded',baseBranch:'main'}]);
  assert.equal(root.querySelectorAll('.conv-repo').length,1);
  assert.match(root.querySelector('.conv-repo-flow').textContent,/feature\/recorded/);
  assert.doesNotMatch(root.querySelector('.conv-repo-flow').textContent,/cu02-smoke/);
 }finally{h.close()}
});

test('missing legacy source stays honest and source text remains escaped',()=>{
 const h=harness();try{
  assert.match(h.render({...mr,sourceBranch:''}).textContent,/没有工作分支记录/);
  const root=h.render({...mr,sourceBranch:'feature/<img src=x onerror=alert(1)>'});
  assert.equal(root.querySelector('img'),null);
  assert.match(root.textContent,/<img/);
 }finally{h.close()}
});

test('Codeup card adapter rejects mismatched or unsafe metadata',()=>{
 const h=harness();try{
  const read=h.w.LoopForgeCodeupDelivery.repository;
  for(const value of [
   {...mr,url:'https://other.example.org/org/app/change/1'},
   {...mr,url:'https://codeup.aliyun.com/other/app/change/1'},
   {...mr,url:'https://codeup.aliyun.com/org/app/change/2'},
   {...mr,url:mr.url+'?token=fake'},
   {...mr,url:'https://user:fake@codeup.aliyun.com/org/app/change/1'},
   {...mr,url:'javascript:alert(1)'},
  ])assert.equal(read(value),null);
 }finally{h.close()}
});

test('GitHub and GitLab branch cards retain their existing routes',()=>{
 const h=harness();try{
  for(const [project,url,webUrl,branchPath] of [
   ['github:acme/app','https://github.com/acme/app/pull/3','https://github.com/acme/app','/acme/app/tree/feature/fix'],
   ['gitlab:gitlab.example.org/group/app','https://gitlab.example.org/group/app/-/merge_requests/3','https://gitlab.example.org/group/app','/group/app/-/tree/feature/fix'],
  ]){
   const root=h.render({...mr,project,url,iid:3,sourceBranch:undefined},[{repository:'app',webUrl,workBranch:'feature/fix',baseBranch:'main'}]);
   assert.equal(root.querySelectorAll('.conv-repo').length,1);
   assert.equal(new URL(root.querySelector('.conv-repo-flow a').href).pathname,branchPath);
   assert.equal(root.querySelectorAll('.conv-repo-actions a').length,2);
  }
  assert.ok(index.indexOf('/app/codeup-delivery.js')<index.indexOf('/app/issue-drawer.js'));
 }finally{h.close()}
});

test('Codeup source follows the MR selected for status and target',()=>{
 const h=harness();try{
  const last={...mr,iid:2,url:'https://codeup.aliyun.com/org/app/change/2',sourceBranch:'feature/second',targetBranch:'release'};
  const root=h.render([mr,last]);
  assert.equal(root.querySelectorAll('.conv-repo').length,1);
  assert.match(root.querySelector('.conv-repo-flow').textContent,/feature\/second.*release/);
  assert.doesNotMatch(root.querySelector('.conv-repo-flow').textContent,/cu02-smoke/);
  assert.equal(root.querySelectorAll('.conv-repo-actions a').length,2);
 }finally{h.close()}
});

test('Codeup repository cards distinguish identical names across paths and hosts',()=>{
 const h=harness();try{
  for(const last of [
   {...mr,project:'codeup:codeup.aliyun.com/another/app',url:'https://codeup.aliyun.com/another/app/change/1'},
   {...mr,project:'codeup:codeup.example.org/org/app',url:'https://codeup.example.org/org/app/change/1'},
  ]){
   const root=h.render([mr,last]);
   assert.equal(root.querySelectorAll('.conv-repo').length,2);
   assert.equal(root.querySelectorAll('.conv-repo-actions a').length,2);
  }
 }finally{h.close()}
});
