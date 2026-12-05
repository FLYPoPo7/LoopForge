// Codeup MR review and explicit user merge. No Agent tool or background merge.
(function(){
 let active=null;
 const esc=v=>escapeHTML(String(v??''));
 const t=(zh,en)=>window.lfT(zh,en);
 const text=v=>esc(window.lfTranslate?.(String(v??''))??v);
 const stateLabel=()=>({opened:t('待合入','Open'),merged:t('已合入','Merged'),closed:t('已关闭','Closed')});
 function button(issue,mr,index,{cls='button ghost small'}={}){
  if(!issue?.id||!window.LoopForgeCodeupDelivery?.repository(mr))return '';
  if(!Number.isInteger(index))index=deliveryMRList(issue).findIndex(m=>m.project===mr.project&&m.iid===mr.iid&&m.url===mr.url);
  if(index<0)return '';
  return `<button type="button" class="${esc(cls)}" data-i18n-skip data-codeup-review-issue="${esc(issue.id)}" data-codeup-review-index="${index}">${t('查看 MR','Review MR')}${mr.iid?` !${esc(mr.iid)}`:''}</button>`;
 }
 function reviewHTML(r){
  const state=stateLabel()[r.state]||t('状态未知','Unknown state');
  const checks=r.state==='opened'?`<p class="codeup-merge-checks">${esc(r.conflictStatus==='NO_CONFLICT'?t('无冲突','No conflicts'):r.conflictStatus==='HAS_CONFLICT'?t('存在冲突','Has conflicts'):t('冲突检查未完成','Conflict check pending'))} · ${esc(r.requirementsPassed?t('Codeup 检查项已通过','Codeup requirements passed'):t('评审或检查项未通过','Review or checks have not passed'))}</p>`:'';
  const commits=r.commits?.length?`<details class="codeup-merge-commits"><summary>${t(`提交（${r.commits.length}）`,`Commits (${r.commits.length})`)}</summary>${r.commits.map(c=>`<div><code data-tip="${esc(c.id)}">${esc(c.id.slice(0,12))}</code> ${esc(c.title)}</div>`).join('')}</details>`:'';
  const diffs=r.changesAvailable?`<section><h3>${t(`文件改动（${r.diffs.length}）`,`Changed files (${r.diffs.length})`)}</h3>${r.diffs.map(d=>`<details class="codeup-merge-file"><summary>${esc(d.newPath||d.oldPath)}${d.renamedFile?` ← ${esc(d.oldPath)}`:''}<span>${d.isBinary?t('二进制','Binary'):d.deletedFile?t('删除','Deleted'):d.newFile?t('新增','Added'):d.renamedFile?t('重命名','Renamed'):t('修改','Modified')}</span></summary><pre>${esc(d.isBinary?t('二进制文件，无文本差异','Binary file, no text diff'):d.diff||t('文件元数据变化，无文本差异','File metadata changed, no text diff'))}</pre></details>`).join('')||`<p class="muted">${t('没有文件内容变化','No file content changes')}</p>`}</section>`:`<p class="muted">${r.state==='opened'?t('请刷新状态以重新查看变更。','Refresh to review the changes.'):t('当前 MR 已结束，不加载新的分支比较。','This MR has ended; no new branch comparison is loaded.')}</p>`;
  return `<div class="codeup-merge-heading"><h2>${esc(r.title)}</h2><span class="hui-badge" data-size="sm" data-tone="${r.state==='merged'?'success':r.state==='closed'?'neutral':'warn'}"><span class="hui-badge-label">${esc(state)}</span></span></div><div class="codeup-merge-branches"><b>${esc(r.sourceBranch)}</b><span>→</span><b>${esc(r.targetBranch)}</b></div><div class="codeup-merge-shas"><span>${t('源提交','Source commit')} <code>${esc(r.sourceCommit||'—')}</code></span><span>${t('目标提交','Target commit')} <code>${esc(r.targetCommit||'—')}</code></span></div>${checks}${r.blockedReason?`<p class="codeup-merge-notice">${text(r.blockedReason)}</p>`:''}${r.description?`<details class="codeup-merge-description"><summary>${t('MR 说明','MR description')}</summary><pre>${esc(r.description)}</pre></details>`:''}${commits}${diffs}${r.canMerge&&r.changesAvailable?`<section class="codeup-merge-options"><label>${t('合并方式','Merge method')}<select class="select" data-codeup-merge-type><option value="no-fast-forward">${t('普通合并（保留合并提交）','Merge commit')}</option><option value="squash">${t('压缩为一个提交','Squash')}</option><option value="rebase">${t('变基合并','Rebase')}</option><option value="ff-only" ${r.supportsFFOnly?'':'disabled'}>${t('仅快进合并','Fast-forward only')}</option></select></label><label>${t('合并提交说明（可选）','Merge message (optional)')}<textarea class="input" maxlength="10000" rows="2" data-codeup-merge-message></textarea></label><label class="codeup-merge-ack"><input type="checkbox" data-codeup-merge-ack>${esc(t('我已查看变更，确认将以上源提交合入','I reviewed these changes and confirm merging into'))} ${esc(r.targetBranch)}</label><p class="muted">${t('使用当前账号的 Codeup 权限，保留源分支。','Uses your current Codeup account and keeps the source branch.')}</p></section>`:''}`;
 }
 function identity(r){return {repositoryId:r.repositoryId,iid:r.iid,url:r.url,sourceBranch:r.sourceBranch,targetBranch:r.targetBranch,sourceCommit:r.sourceCommit,targetCommit:r.targetCommit}}
 function updateIssue(issue){
  if(!issue||typeof state==='undefined')return;
  const list=state.data?.issues||[],at=list.findIndex(x=>x.id===issue.id);
  if(at>=0)list[at]={...list[at],...issue};
  if(state.issueDetailData?.issue?.id===issue.id){state.issueDetailData.issue={...state.issueDetailData.issue,...issue};if(typeof renderIssueDetailTab==='function')renderIssueDetailTab()}
  if(typeof renderIssues==='function')renderIssues();
 }
 function setButtons(p){
  const can=p.review?.canMerge&&p.review?.changesAvailable&&!p.needsRefresh&&p.dialog.querySelector('[data-codeup-merge-ack]')?.checked;
  p.merge.disabled=!!p.busy||!can;p.refresh.disabled=!!p.busy||!!p.loading;p.close.disabled=!!p.busy;
  p.merge.textContent=p.busy?t('正在合并…','Merging…'):t('合并 MR','Merge MR');
 }
 async function load(p){
  if(p.busy||p.loading)return;
  p.loading=true;p.review=null;p.needsRefresh=true;p.message.textContent='';p.body.innerHTML=`<p class="muted">${t('正在读取 Codeup MR 与变更…','Loading Codeup MR and changes…')}</p>`;setButtons(p);
  try{
   const result=await api(p.endpoint);
   if(active!==p||!p.dialog.isConnected)return;
   p.review=result.review;p.actorId=result.actorId;p.needsRefresh=false;p.caption.textContent=`${result.repositoryName||'Codeup'} · MR !${p.review.iid}`;
   p.body.innerHTML=reviewHTML(p.review);
   const select=p.dialog.querySelector('[data-codeup-merge-type]');if(select)window.HuiSelect?.enhance(select);
   updateIssue(result.issue);p.message.textContent=window.lfTranslate?.(result.message)||result.message||'';
  }catch(e){if(active===p){p.body.textContent=window.lfTranslate?.(e.message)||e.message||t('无法读取 MR，请刷新重试','Could not load MR. Refresh to retry.')}}
  p.loading=false;if(active===p)setButtons(p);
 }
 async function merge(p){
  if(p.merge.disabled||p.busy||p.suspended||!p.review)return;
  const r=p.review,incoming={actorId:p.actorId,expected:identity(r),mergeType:p.dialog.querySelector('[data-codeup-merge-type]').value,mergeMessage:p.dialog.querySelector('[data-codeup-merge-message]').value,confirmed:true};
  // The shared confirmation is outside the native modal: release it first.
  p.suspended=true;p.dialog.close();
  const confirmed=await afConfirm({title:t('确认合并 MR','Confirm MR merge'),message:t(`MR !${r.iid}：${r.sourceBranch} → ${r.targetBranch}\n源提交：${r.sourceCommit}\n将按当前账号权限合并，保留源分支。`,`MR !${r.iid}: ${r.sourceBranch} → ${r.targetBranch}\nSource commit: ${r.sourceCommit}\nMerge with your current account and keep the source branch.`),confirmText:t('确认合并','Confirm merge')});
  if(active!==p)return;
  p.suspended=false;p.dialog.showModal();
  if(!confirmed){const ack=p.dialog.querySelector('[data-codeup-merge-ack]');if(ack)ack.checked=false;setButtons(p);return}
  p.busy=true;setButtons(p);p.message.textContent=t('正在核对最新提交并请求 Codeup 合并…','Checking current commits and requesting Codeup merge…');
  try{
   const result=await api(p.endpoint,{method:'POST',body:JSON.stringify(incoming)});
   updateIssue(result.issue);
   if(active!==p)return;
   p.review=result.review;p.needsRefresh=true;p.body.innerHTML=reviewHTML({...result.review,canMerge:false});p.message.textContent=window.lfTranslate?.(result.message)||result.message||t('请刷新状态核对结果','Refresh to verify the result');
   toast(result.merged?(result.deliverySynced?t('MR 已合入','MR merged'):t('MR 已合入，交付状态等待同步','MR merged; delivery sync pending')):t('合并结果待确认，请刷新状态','Merge result unconfirmed. Refresh to check.'),result.merged&&result.deliverySynced?'ok':'info');
  }catch(e){if(active===p){p.needsRefresh=true;p.message.textContent=t('合并结果未确认，请先刷新状态','Merge result unconfirmed. Refresh first.')+(e.message?' '+(window.lfTranslate?.(e.message)||e.message):'');toast(p.message.textContent,'err')}}
  finally{if(active===p){p.busy=false;setButtons(p)}}
 }
 async function open(issueId,index){
  if(active?.busy)return toast(t('请等待当前 MR 合并结果','Wait for the current MR merge result'));
  if(active){const previous=active;previous.dialog.close();previous.dialog.remove();if(active===previous)active=null}
  const dialog=document.createElement('dialog');dialog.className='codeup-merge-dialog';dialog.setAttribute('aria-label',t('Codeup MR 详情与合并','Codeup MR review and merge'));dialog.setAttribute('data-i18n-skip','');
  dialog.innerHTML=`<header><b data-codeup-caption>Codeup MR</b><button type="button" class="button ghost small" data-codeup-close aria-label="${t('关闭 MR 详情','Close MR details')}">${t('关闭','Close')}</button></header><div class="codeup-merge-body"></div><footer><p role="status" aria-live="polite"></p><div><button type="button" class="button ghost" data-codeup-refresh>${t('刷新状态','Refresh status')}</button><button type="button" class="button primary" data-codeup-submit disabled>${t('合并 MR','Merge MR')}</button></div></footer>`;
  document.body.appendChild(dialog);
  const p={dialog,issueId,index,endpoint:`/api/issues/${encodeURIComponent(issueId)}/codeup-mrs/${index}`,body:dialog.querySelector('.codeup-merge-body'),caption:dialog.querySelector('[data-codeup-caption]'),message:dialog.querySelector('[role="status"]'),close:dialog.querySelector('[data-codeup-close]'),refresh:dialog.querySelector('[data-codeup-refresh]'),merge:dialog.querySelector('[data-codeup-submit]'),busy:false,needsRefresh:true,review:null,suspended:false};
  active=p;
  p.close.onclick=()=>dialog.close();p.refresh.onclick=()=>load(p);p.merge.onclick=()=>merge(p);dialog.addEventListener('change',()=>setButtons(p));
  // Native Escape closes this dialog, not the requirement drawer underneath.
  dialog.addEventListener('keydown',e=>{if(e.key==='Escape')e.stopPropagation()});
  dialog.addEventListener('cancel',e=>{if(p.busy)e.preventDefault()});
  dialog.addEventListener('close',()=>{if(p.suspended)return;if(active===p)active=null;dialog.remove()});
  dialog.showModal();await load(p);
 }
 document.addEventListener('click',e=>{const b=e.target.closest?.('[data-codeup-review-issue]');if(!b)return;const index=Number(b.dataset.codeupReviewIndex);if(Number.isInteger(index)&&index>=0){e.preventDefault();void open(b.dataset.codeupReviewIssue,index)}});
 window.LoopForgeCodeupMerge={button,open,reviewHTML};
})();
