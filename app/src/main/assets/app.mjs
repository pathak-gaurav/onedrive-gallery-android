import {bytes,filterGroups,markExtras,selectFile,selectionPlans} from './model.mjs';
import {mediaDate,filterPhone,extraCloudFilters,mergeLiveRows,selectablePhone,phoneSelectionBreakdown,elapsedSeconds,networkPauseError} from './gallery-model.mjs';
const $=id=>document.getElementById(id),pending=new Map();let seq=0;
function api(op,body={}){return new Promise((resolve,reject)=>{const id=String(++seq);pending.set(id,{resolve,reject});if(!window.Native){pending.delete(id);reject(new Error('This screen runs inside the Android app.'));return;}window.Native.request(id,op,JSON.stringify(body));});}
window.nativeResult=(id,json)=>{const promise=pending.get(String(id));if(!promise)return;pending.delete(String(id));try{const data=JSON.parse(json);if(data.error)promise.reject(new Error(data.error));else promise.resolve(data);}catch(e){promise.reject(e);}};
const s={mode:'all',reports:{},queues:{all:new Map(),folder:new Map()},media:[],mediaMap:new Map(),phoneSelected:new Set(),selecting:false,page:0,folder:[],busy:false,signedIn:false,permissions:{},watching:false,authURL:'',jobHandled:'',filters:{},phoneFresh:false,streamId:0,cursor:0,liveInfo:{},phoneCards:new Map(),confirming:false};
const filterIds=['search','min','max','type','sort','status-filter','date-from','date-to','format'];
const node=(tag,cls,text)=>{const n=document.createElement(tag);if(cls)n.className=cls;if(text!==undefined)n.textContent=text;return n;};
const asOf=file=>file.persisted&&file.statusAsOf?' · as of '+new Date(file.statusAsOf).toLocaleDateString(undefined,{month:'numeric',day:'numeric'}):'';
const message=(text,error=false)=>{$('notice').textContent=text;$('notice').classList.toggle('error',error);};
const guarded=fn=>async(...args)=>{try{await fn(...args);}catch(e){message(e.message,true);}};
const report=()=>s.reports[s.mode];
const canInterrupt=()=>s.mode==='phone'&&s.jobOperation==='compare';
function currentFolder(){return s.folder.at(-1)||{id:'',path:''};}
function setBusy(busy){s.busy=busy;$('grant').disabled=busy;for(const id of ['login','rescan','compare','scan-folder','mark','review','permission','folder-up','browse-upload','reconnect','include-shared'])$(id).disabled=busy;$('mark').disabled=busy&&!canInterrupt();for(const b of $('folders').querySelectorAll('button'))b.disabled=busy;for(const box of $('results').querySelectorAll('input[type=checkbox]'))box.disabled=busy&&!canInterrupt();updateSelection();}
function filters(){return Object.fromEntries(filterIds.map(id=>[id,$(id).value]));}
function filtered(){
 const f=filters();if(Number(f.min)<0||Number(f.max)<0||f.min!==''&&f.max!==''&&Number(f.min)>Number(f.max))throw new Error('Use a maximum size at least as large as the minimum.');
 if(s.mode!=='phone')return extraCloudFilters(filterGroups(report()?.groups||[],{...f,copies:'2'}),f);
 return filterPhone(s.media,f);
}
function showDestination(){
 const path=$('upload-folder').value||'OneDrive root';
 $('destination-label').textContent=path+($('preserve-albums').checked?' + phone folders':'');
}
$('upload-folder').oninput=showDestination;
$('preserve-albums').onchange=showDestination;
$('dock-clear').onclick=()=>$('clear').click();
$('dock-upload').onclick=guarded(reviewPhoneUpload);
$('dock-delete').onclick=guarded(()=>reviewPhoneDeletion(phoneSelectionBreakdown(s.media,s.phoneSelected,s.phoneFresh).files));
$('dock-review').onclick=()=>$('review').click();
function openSheet(id){
 const sheet=$(id);
 sheet.showModal();
 sheet.scrollTop=0;
}
$('welcome-art').append($('art').content.cloneNode(true));
$('settings').onclick=()=>openSheet('preferences');
$('filter-open').onclick=()=>openSheet('filters');
$('upload-destination').onclick=()=>openSheet('destination');
$('grant').onclick=()=>$('permission').click();
for(const done of document.querySelectorAll('.done'))done.onclick=()=>done.closest('dialog').close();
function detailSheet(file,body,openPreview){
 const dialog=node('dialog'),close=node('button','done','Close');
 const open=node('button','primary',file.type==='video'?'Play video':'View photo');
 open.onclick=openPreview;
 dialog.append(node('h2','',file.name),body,open,close);
 document.body.append(dialog);
 close.onclick=()=>dialog.close();
 dialog.onclose=()=>dialog.remove();
 dialog.showModal();
}
function reportTime(value){return value?new Date(value).toLocaleString():'Not finished yet';}
function closeableDialog(titleText){
 const dialog=node('dialog'),title=node('h2','',titleText),content=node('div','dialog-content'),close=node('button','done','Close');
 title.tabIndex=-1;
 dialog.append(title,content,close);
 document.body.append(dialog);
 close.onclick=()=>dialog.close();
 dialog.addEventListener('close',()=>dialog.remove(),{once:true});
 dialog.showModal();
 return {dialog,content};
}
function statGrid(rows){
 const grid=node('div','report-stats');
 for(const [label,value] of rows){const cell=node('div');cell.append(node('strong','',Number(value||0).toLocaleString()),node('span','',label));grid.append(cell);}
 return grid;
}
function reportList(items,empty,renderItem){
 if(!items?.length)return node('p','muted',empty);
 const list=node('ul','review-list');
 for(const item of items.slice(0,200))list.append(renderItem(item));
 if(items.length>200)list.append(node('li','muted',(items.length-200).toLocaleString()+' more not shown'));
 return list;
}
function renderScanReport(content,r){
 content.replaceChildren();
 const state=node('p','scan-state '+(r.complete?'complete':'incomplete'),(r.complete?'Scan complete':'Scan incomplete')+(r.verificationPending?' · folder verification is resumable':''));
 content.append(state,statGrid([['Folders',r.folders],['Files',r.files],['Photos',r.photos],['Videos',r.videos],['No checksum',r.noChecksum]]));
 const dates=node('p','muted','Last completed scan: '+reportTime(r.updated)+' · Folder verification: '+reportTime(r.verified));
 content.append(dates,node('p','muted','Shared folders: '+(r.includeShared?'included in this scan, match-only':'excluded in this scan')));
 if(r.lastError)content.append(node('p','error','Last scan error: '+r.lastError));
 content.append(node('h3','','Excluded from the scan'));
 content.append(reportList(r.excluded,'No excluded folders or shared items were seen.',item=>{
  const line=node('li','',item.name+' — '+item.reason);
  if(item.path)line.append(node('div','metadata',item.path));
  return line;
 }));
 if(r.excludedTotal>(r.excluded||[]).length)content.append(node('p','muted',(r.excludedTotal-(r.excluded||[]).length).toLocaleString()+' more excluded items are not shown.'));
 if(r.orphans?.length){
  content.append(node('h3','','Files with unresolved folders'));
  content.append(reportList(r.orphans,'',item=>node('li','',item.name+' — '+item.reason)));
 }
 content.append(node('h3','','Top-level folders'));
 content.append(reportList(r.topFolders,'No folders have been indexed yet.',folder=>{
  const line=node('li','folder-count');
  line.append(node('strong','',folder.name),node('span','',folder.folders.toLocaleString()+' folders · '+folder.files.toLocaleString()+' files · '+folder.photos.toLocaleString()+' photos · '+folder.videos.toLocaleString()+' videos'+(folder.noChecksum?' · '+folder.noChecksum.toLocaleString()+' no checksum':'')));
  return line;
 }));
 content.append(node('p','muted','Shared folders are match-only. Personal Vault content is never scanned. Cloud links and access tokens are not included in this report.'));
}
async function showScanReport(){
 const {dialog,content}=closeableDialog('OneDrive scan report');
 content.append(node('p','muted','Reading the saved scan report…'));
 try{
  const r=await api('scanReport');
  if(dialog.open)renderScanReport(content,r);
 }catch(e){if(dialog.open)content.replaceChildren(node('p','error',e.message));}
}
function candidateList(items,empty){
 return reportList(items,empty,item=>{
  const line=node('li','',item.path);
  line.append(node('div','metadata',bytes(item.size)+' · '+item.checksum+(item.shared?' · Shared folder':'' )+(item.unresolved?' · Cloud folder unresolved':'')));
  return line;
 });
}
async function showMatchExplanation(file){
 const {dialog,content}=closeableDialog('Why is this not backed up?');
 content.append(node('p','muted','Checking the cloud index for '+file.name+'…'));
 try{
  const r=await api('explainMatch',{id:file.id});
  if(!dialog.open)return;
  content.replaceChildren();
  content.append(node('p','scan-state '+(r.scanComplete?'complete':'incomplete'),r.scanComplete?'The OneDrive scan was complete.':'The OneDrive scan was incomplete, so this answer can change after Refresh.'));
  content.append(node('h3','','Same-size cloud files ('+Number(r.sameSize||0).toLocaleString()+')'));
  content.append(candidateList(r.sameSizeCandidates,'No cloud file has exactly the same size.'));
  content.append(node('h3','','Cloud files with this name ('+Number(r.sameName||0).toLocaleString()+')'));
  content.append(candidateList(r.sameNameFiles,'No cloud file has this exact name.'));
  content.append(node('p','muted','Checksums are compared when both sides have one. A same-size file with a different checksum is different content; this explanation never changes the backup status by itself.'));
 }catch(e){if(dialog.open)content.replaceChildren(node('p','error',e.message));}
}
function layout(items){
 const phone=s.mode==='phone',folder=s.mode==='folder',ready=phone?s.media.length>0:!!report();
 $('filter-open').hidden=!ready;
 $('intro').hidden=ready||folder;
 if(!$('intro').hidden&&!$('intro').firstChild)$('intro').append($('art').content.cloneNode(true));
 $('page-name').textContent=phone?'Library':folder?'Folders':'Duplicates';
 document.body.dataset.mode=s.mode;
 const symbol=$('intro').querySelector('svg > path:last-child');
 if(symbol)symbol.setAttribute('d',phone?'M245 143v-22m-9 9 9-9 9 9':'M235 131l7 7 14-14');
 document.body.classList.toggle('ready',ready);
 document.body.classList.toggle('selecting',phone&&s.selecting);
 $('select-mode').hidden=!phone||!ready;
 $('select-mode').textContent=s.selecting?'Done':'Select';
 $('select-mode').setAttribute('aria-pressed',String(s.selecting));
 $('status-chips').hidden=!phone||!ready;
 document.querySelector('.actions').hidden=!ready;
 document.querySelector('.section-heading').hidden=phone||folder&&!ready;
 $('upload-destination').hidden=!phone;
 $('sync-title').textContent=ready?s.media.length.toLocaleString()+' on this phone':'Check your backups';
 $('sync-copy').textContent=ready?(s.phoneFresh?'Comparison complete':s.busy?'Checking OneDrive…':'Continue to update matches'):'Find photos and videos missing from OneDrive.';
 $('mark').disabled=!items.length||(s.busy&&!canInterrupt());
 $('filter-open').classList.toggle('active',filterIds.some(id=>id!=='status-filter'&&$(id).value!==defaultFilter(id)));
 for(const option of $('sort').options)option.hidden=phone&&['savings','copies'].includes(option.value);
}
function updateSelection(){
 const phone=s.mode==='phone';let n=0;
 if(phone)n=s.phoneSelected.size;else for(const ids of s.queues[s.mode].values())n+=ids.size;
 const blocked=(s.busy&&!canInterrupt())||s.confirming;
 if(phone){
  const breakdown=phoneSelectionBreakdown(s.media,s.phoneSelected,s.phoneFresh);
  $('dock-upload').textContent=`Upload (${breakdown.uploadable.length})`;
  $('dock-upload').disabled=blocked||!n;
  $('dock-delete').textContent=`Delete from phone (${n})`;
  $('dock-delete').disabled=blocked||!n;
 }else{
  $('review').textContent=`Review deletion (${n})`;
  $('review').className='danger';$('review').disabled=blocked||!n||!report()?.fresh;
  $('dock-review').textContent=$('review').textContent;
  $('dock-review').disabled=$('review').disabled;
  $('dock-review').className=$('review').className;
 }
 $('dock-upload').hidden=!phone;$('dock-delete').hidden=!phone;$('dock-review').hidden=phone;
 $('selection-dock').hidden=!n||s.busy&&!canInterrupt();
 document.body.classList.toggle('has-selection',!$('selection-dock').hidden);
 $('clear').disabled=(s.busy&&!canInterrupt())||!n;
 $('selection-note').hidden=!(phone&&s.selecting);
 if(phone)$('selection-note').textContent=n?`${n} selected. Choose Upload or Delete from phone below.`:'Tap photos to select them, then choose Upload or Delete from phone below.';
}
function copyCard(file,group,reuse){
 const phone=!group,card=node('article','copy');const selected=phone?s.phoneSelected.has(file.id):s.queues[s.mode].get(group.id)?.has(file.id);card.classList.toggle('selected',!!selected);
 const showPreview=()=>api('preview',{source:phone?'phone':'cloud',id:file.id,driveId:file.driveId||''}),openPreview=guarded(showPreview);
 const preview=reuse||node('button','preview');preview.type='button';
 const previewLabel=()=>phone&&s.selecting?`${check.checked?'Deselect':'Select'} ${file.name}`:`${file.type==='video'?'Play':'Preview'} ${phone?file.name:file.path}`;
 const blocked=()=>'Wait for the current task or pause it before changing selection.';
 preview.onclick=guarded(async()=>{if(phone&&s.selecting){if(check.disabled){message(blocked(),true);return;}check.click();return;}await showPreview();});
 if(!reuse){const image=node('img');image.loading='lazy';image.decoding='async';image.alt=file.name;image.src=`/thumb/${phone?'phone':'cloud'}?id=${encodeURIComponent(file.id)}&drive=${encodeURIComponent(file.driveId||'')}`;image.addEventListener('error',()=>{image.remove();preview.append(node('span','placeholder',file.type==='video'?'▷':'▧'));},{once:true});preview.append(image);}preview.classList.toggle('video',file.type==='video');if(phone){preview.querySelector('.tile-status')?.remove();const overlay=node('span','tile-status '+file.status,({uploaded:'✓',missing:'!',possible:'≈',unknown:'?'})[file.status]||'');overlay.setAttribute('aria-hidden','true');preview.append(overlay);}card.append(preview);
 const body=node('div','copy-body'),label=node('label');const check=node('input');check.type='checkbox';check.dataset.file=file.id;check.checked=!!selected;check.disabled=s.busy&&!canInterrupt();
 check.setAttribute('aria-label',`${phone?'Select':'Delete'} ${phone?file.album+file.name:file.path}`);preview.setAttribute('aria-label',previewLabel());
 check.onchange=()=>{if(phone){const cached=s.phoneCards.get(file.id);if(cached)cached.key=null;if(check.checked)s.phoneSelected.add(file.id);else s.phoneSelected.delete(file.id);preview.setAttribute('aria-label',previewLabel());}else if(!selectFile(group,s.queues[s.mode],file.id,check.checked)){check.checked=false;message('Keep at least one copy in every group.',true);}card.classList.toggle('selected',check.checked);updateSelection();};
 label.append(check,document.createTextNode(phone?'Select':'Select to delete'));body.append(label);
 if(phone){const status={uploaded:file.locationStripped?'Backed up (without location)':file.provisional?'Match found · checking changes':'Already uploaded',missing:'Not uploaded',possible:'Possible copy in OneDrive',unknown:'Needs review',pending:'Checking OneDrive…',hashing:'Reading original…'}[file.status]||file.status;body.append(node('p','badge '+file.status,status+asOf(file)));if(file.locationStripped)body.append(node('p','metadata','The OneDrive copy matches the file without location metadata. It is not enough verification for phone deletion.'));if(file.status==='possible')body.append(node('p','metadata','A same-name OneDrive copy has matching capture details but different bytes. It is not a verified backup and is excluded from upload.'));}
 body.append(node('p','path',phone?(file.album||'')+file.name:file.path));
 const dims=file.width&&file.height?`${file.width} × ${file.height} · `:'';const date=new Date(mediaDate(file));body.append(node('div','metadata',`${bytes(file.size)} · ${dims}${file.taken?'Taken':'Modified'} ${date.toLocaleString()}${file.duration?' · '+Math.round(file.duration/1000)+' sec':''}`));
 if(!phone){const open=node('button','',file.type==='video'?'▶ Play video':'Open preview');open.onclick=openPreview;body.append(open);}
 if(phone){if(file.message)body.append(node('p','metadata',file.message));if(['missing','unknown','possible'].includes(file.status)){const why=node('button','','Why is this not backed up?');why.onclick=guarded(()=>showMatchExplanation(file));body.append(why);}for(const match of file.matches||[]){const b=node('button','',`OneDrive ↗ ${match.path}`);b.onclick=guarded(()=>api('open',{url:match.webUrl}));body.append(b);}for(const match of file.possible||[]){const b=node('button','',`Possible copy ↗ ${match.path}`);b.onclick=guarded(()=>api('open',{url:match.webUrl}));body.append(b);}}
 else {const open=node('button','','OneDrive ↗');open.onclick=guarded(()=>api('open',{url:file.webUrl}));const keep=node('button','','Keep this copy; mark others');keep.disabled=s.busy;keep.onclick=()=>{s.queues[s.mode].set(group.id,new Set(group.files.filter(f=>f.id!==file.id).map(f=>f.id)));render();};body.append(open,keep);}
 if(phone){
  const info=node('button','tile-info');
  const state=body.querySelector('.badge');
  info.textContent=(({uploaded:file.locationStripped?'No location':file.provisional?'Checking':'Backed up',missing:'Missing',possible:'Possible',pending:'Checking',hashing:'Checking',unknown:'Review'})[file.status]||file.status)+asOf(file);
  info.classList.add(file.status);
  info.setAttribute('aria-label',state.textContent+'. Details for '+file.name);
  info.onclick=()=>detailSheet(file,body,openPreview);
  label.className='pick';label.replaceChildren(check);
  card.append(label,info);
 }else card.append(body);
 return card;
}
function render(){
 const items=filtered(),phone=s.mode==='phone',pageSize=phone?60:12;const max=Math.max(1,Math.ceil(items.length/pageSize));s.page=Math.min(s.page,max-1);const result=$('results');result.replaceChildren();
 layout(items);if(!items.length&&(phone?s.media.length:report()))result.append(node('div','empty',phone?(s.media.length?'No local files match these filters.':'Compare your phone to see what’s already uploaded.'):(report()?'No duplicate groups found in this scan.':'Start a scan to find duplicate candidates.')));
 const visible=items.slice(s.page*pageSize,(s.page+1)*pageSize);
 if(phone){const grid=node('div','phone-grid'),next=new Map();for(const file of visible){const key=`${file.version}:${s.phoneSelected.has(file.id)}:${s.busy}:${s.phoneFresh}:${s.selecting}`,old=s.phoneCards.get(file.id);const card=old?.key===key?old.card:copyCard(file,null,old?.card.querySelector('.preview'));next.set(file.id,{key,card});if(['newest','oldest'].includes($('sort').value)){
 const date=new Date(mediaDate(file)),month=Number.isFinite(+date)?date.toLocaleDateString(undefined,{month:'long',year:'numeric'}):'Undated';
 if(grid.dataset.month!==month){grid.dataset.month=month;grid.append(node('h3','month',month));}
 }grid.append(card);}s.phoneCards=next;result.append(grid);$('counts').textContent=`${items.length.toLocaleString()} items`;renderChips();}
 else {for(const g of visible){const panel=node('section','group'),heading=node('div','group-heading');heading.append(node('h3','',g.files[0].name),node('span','',`${g.files.length} copies · ${bytes(g.savings)} extra`));const copies=node('div','copies');g.files.forEach(f=>copies.append(copyCard(f,g)));panel.append(heading,copies);result.append(panel);}$('counts').textContent=`${items.length} groups · ${bytes(items.reduce((sum,g)=>sum+g.savings,0))} potential recovery`;}
 $('pagination').hidden=items.length<=pageSize;$('page-count').textContent=`${s.page+1} / ${max}`;$('first').disabled=$('previous').disabled=s.page===0;$('next').disabled=$('last').disabled=s.page+1>=max;updateSelection();
}
async function browse(){const f=currentFolder();$('folder-path').textContent=f.path||'OneDrive';$('folder-up').disabled=s.busy||s.folder.length===0;$('folders').replaceChildren(node('p','muted','Loading folders…'));const data=await api('folders',{id:f.id});$('folders').replaceChildren();for(const dir of data.folders){const b=node('button','folder-item',dir.name);b.onclick=guarded(async()=>{s.folder.push({...dir,path:[f.path,dir.name].filter(Boolean).join('/')});await browse();});$('folders').append(b);}if(!data.folders.length)$('folders').append(node('p','muted','No subfolders. You can scan this folder.'));}
async function changeMode(mode){
 clearTimeout(filterTimer);s.filters[s.mode]=filters();s.mode=mode;
 $('rescan').hidden=mode==='phone';
 $('view-title').hidden=mode==='phone';
 if($('filters').open)$('filters').close();
 window.scrollTo(0,0);if(mode!=='phone')s.selecting=false;s.page=0;populateFormats();for(const id of filterIds)if(s.filters[mode])$(id).value=s.filters[mode][id];else $(id).value=defaultFilter(id);
 for(const m of ['all','folder','phone'])$(`tab-${m}`).setAttribute('aria-selected',String(mode===m));$('folder-controls').hidden=mode!=='folder';$('phone-controls').hidden=mode!=='phone';$('cloud-filters').hidden=mode==='phone';$('phone-filter').hidden=mode!=='phone';
 $('status-chips').hidden=mode!=='phone';$('view-title').textContent=mode==='phone'?'Your phone library':mode==='folder'?'Folder duplicates':'Free up space';$('rescan').textContent=mode==='phone'?'Continue / refresh':mode==='folder'?'Rescan folder':'Scan OneDrive';$('mark').textContent=mode==='phone'?'Select all':'Mark extras';setScope();render();if(mode==='folder')await browse();
}
function defaultFilter(id){return ['search','min','max','date-from','date-to'].includes(id)?'':id==='sort'?(s.mode==='phone'?'newest':'savings'):'all';}
function populateFormats(){const current=$('format').value;const files=s.mode==='phone'?s.media:(report()?.groups||[]).flatMap(g=>g.files);const extensions=[...new Set(files.map(f=>f.name.includes('.')?f.name.split('.').at(-1).toLowerCase():'').filter(Boolean))].sort();$('format').replaceChildren(new Option('All formats','all'));for(const ext of extensions)$('format').append(new Option(ext.toUpperCase(),ext));$('format').value=extensions.includes(current)?current:'all';}
async function chooseUploadFolder(){
 const stack=[],dialog=node('dialog'),title=node('h2','','Upload destination'),location=node('p','path','OneDrive'),up=node('button','','↑ Parent'),folders=node('div','folders'),use=node('button','primary','Use this folder'),close=node('button','','Cancel'),actions=node('div','row');actions.append(close,use);dialog.append(title,location,up,folders,actions);document.body.append(dialog);dialog.showModal();dialog.addEventListener('close',()=>dialog.remove(),{once:true});
 let request=0;async function load(){const generation=++request,f=stack.at(-1)||{id:'',path:''};location.textContent=f.path||'OneDrive root';up.disabled=!stack.length;use.disabled=true;folders.replaceChildren(node('p','muted','Loading…'));try{const data=await api('folders',{id:f.id});if(generation!==request)return;folders.replaceChildren();for(const dir of data.folders){const b=node('button','folder-item',dir.name);b.onclick=guarded(async()=>{stack.push({...dir,path:[f.path,dir.name].filter(Boolean).join('/')});await load();});folders.append(b);}if(!data.folders.length)folders.append(node('p','muted','No subfolders'));use.disabled=false;}catch(e){folders.replaceChildren(node('p','error',e.message));}}
 up.onclick=guarded(async()=>{stack.pop();await load();});close.onclick=()=>dialog.close();use.onclick=()=>{$('upload-folder').value=stack.at(-1)?.path||'';showDestination();dialog.close();};await load();
}
function setScope(){
 $('compare').textContent=s.phoneFresh?'Refresh':s.media.length?'Continue':'Compare';
 const r=report();$('scope').textContent=s.mode==='phone'?(s.phoneFresh?'Comparison complete. Tap a photo to preview it.':s.busy?'Results appear live. Unmatched files stay “Checking” until OneDrive finishes.':'Continue comparison to refresh or resume saved progress.'):r?`${s.mode==='folder'?(r.folderPath||'OneDrive')+' · ':''}${r.fresh?'Updated':'Obsolete; rescan required'} ${new Date(r.scannedAt).toLocaleString()}`:s.mode==='all'?'Find matching files across OneDrive and choose which copies to keep.':'Choose a folder to scan.';}
function renderChips(){const counts={...s.liveInfo.counts,all:s.media.length};counts.pending=(counts.pending||0)+(counts.hashing||0);if(!s.liveInfo.counts||s.liveInfo.hasMore){for(const key of ['uploaded','missing','possible','unknown','pending'])counts[key]=0;for(const f of s.media)counts[f.status==='hashing'?'pending':f.status]++;}for(const b of $('status-chips').querySelectorAll('button')){b.querySelector('strong').textContent=(counts[b.dataset.status]||0).toLocaleString();b.setAttribute('aria-pressed',String($('status-filter').value===b.dataset.status));}}
async function drainLive(max=4){let changed=false;for(let i=0;i<max;i++){let update=await api('comparison',{since:s.cursor});if(!update.id)break;if(update.id!==s.streamId){if(s.cursor)update=await api('comparison',{since:0});s.phoneSelected.clear();s.phoneCards.clear();changed=true;}const merged=mergeLiveRows(s.mediaMap,update,s.streamId);s.streamId=merged.id;s.cursor=merged.cursor;s.liveInfo=update;changed=changed||!!update.rows?.length;if(!update.hasMore)break;}if(changed){const added=s.media.length!==s.mediaMap.size;s.media=[...s.mediaMap.values()];if(added&&s.mode==='phone')populateFormats();}s.phoneFresh=!!s.liveInfo.complete;return changed;}
async function start(operation,body={}){await api('start',{operation,body});if(['scan','compare','upload','delete','verifyPhoneDelete'].includes(operation))s.phoneFresh=false;s.jobHandled='';s.rewatch=true;setBusy(true);await watch();}
async function poll(){
 const state=await api('status');s.permissions=state.permissions;s.signedIn=state.signedIn;if(s.includeShared!==state.includeShared){s.includeShared=state.includeShared;$('include-shared').checked=!!state.includeShared;}$('connect').hidden=s.signedIn;$('connected').hidden=!s.signedIn;$('settings').hidden=!s.signedIn;$('grant').hidden=state.permissions.full&&state.permissions.originals;
 $('permission-note').textContent=state.permissions.full&&state.permissions.originals?'All local photos and videos allowed.':'Allow all photos/videos and original metadata for a complete comparison.';$('permission').textContent=state.permissions.full?'Manage access':'Allow gallery access';
 const login=state.login;if(login?.status==='running'&&login.url){$('reopen-login').hidden=false;if(s.authURL!==login.url){s.authURL=login.url;await api('openLogin');}}
 return state;
}
async function watch(){
 if(s.watching)return;s.watching=true;let failures=0;
 const behind=state=>state.comparison?.id&&(state.comparison.id!==s.streamId||state.comparison.version>s.cursor);
 try{while(true){
  try{
   const state=await poll();failures=0;const job=state.job;s.jobOperation=job.operation;const running=job.status==='running';setBusy(running);$('activity').hidden=!running;
   if(behind(state)){const changed=await drainLive();if(changed&&s.mode==='phone')render();}
   const scan=state.scan||{};$('scan-stats').hidden=!['scan','compare','upload','delete','verifyPhoneDelete'].includes(job.operation);$('cloud-count').textContent=(scan.files||0).toLocaleString();$('local-count').textContent=(state.comparison?.counts?.uploaded||0).toLocaleString();
   const scanDetail=scan.phase==='verifying'?(scan.repairTotal?`Repairing file checksums — ${scan.repairFiles||0} of ${scan.repairTotal}`:`Verifying every OneDrive folder — ${(scan.verifyFolders||0).toLocaleString()} checked${scan.verifyPending?`, ${scan.verifyPending.toLocaleString()} waiting`:''}`):scan.phase==='shared'?'Checking shared folders added to OneDrive':scan.phase==='rebuilding'?'The saved scan expired — rebuilding the OneDrive index':scan.phase==='complete'?'OneDrive index complete':scan.resuming?`Resuming the saved scan — ${(scan.files||0).toLocaleString()} files found so far`:scan.incremental?'Checking for OneDrive changes':`First full scan — ${(scan.files||0).toLocaleString()} files found so far`;
   if(running&&!job.startedAt&&!s.jobStarted)s.jobStarted=Date.now();if(!running)s.jobStarted=0;
   const elapsed=elapsedSeconds(Date.now(),job.startedAt||s.jobStarted),clock=elapsed>=5?` · ${Math.floor(elapsed/60)}:${String(elapsed%60).padStart(2,'0')} elapsed`:'';
   const scanState=(scan.retrying?scan.retrying+'. ':'')+scanDetail+(scan.sharedError?'. '+scan.sharedError:'');$('page-progress').textContent=scanState+clock+(running&&!scan.incremental&&scan.phase!=='complete'&&scan.phase!=='verifying'?'. You can keep browsing — matches appear as they are found.':'');
   if(job.deletionDone)document.getElementById('review-dialog')?.close();
   if(running){$('activity-message').textContent=job.message;setScope();if(scan.phase==='verifying'&&scan.repairTotal){$('progress').max=scan.repairTotal;$('progress').value=scan.repairFiles||0;}else if(job.total){$('progress').max=job.total;$('progress').value=job.done;}else $('progress').removeAttribute('value');await new Promise(r=>setTimeout(r,1000));continue;}
   const fingerprint=JSON.stringify(job);
   if((job.status==='complete'||job.status==='error')&&s.jobHandled!==fingerprint){
    if(job.status==='error'){s.jobHandled=fingerprint;document.getElementById('review-dialog')?.close();message(job.message,true);}
    else{await completed(job.operation,await api('result'));s.jobHandled=fingerprint;}
   }
   const networkPause=networkPauseError(job);
   if(networkPause){
    const key=networkPause.operation+'|'+(job.message||'');s.networkAttempts=s.networkAttempts||{};
    if(!s.networkPaused||s.networkPaused.key!==key)s.networkPaused={...networkPause,key,attempts:s.networkAttempts[key]||0};
    if(state.online!==false&&s.networkPaused.attempts<3){
     const resume=s.networkPaused;s.networkAttempts[key]=resume.attempts+1;message('Connection is available again. Resuming the saved scan…');
     await api('start',{operation:resume.operation,body:resume.body});s.jobHandled='';s.rewatch=true;s.networkPaused=null;continue;
    }
    if(s.networkPaused.attempts<3){await new Promise(r=>setTimeout(r,2000));continue;}
   }else if(running)s.networkPaused=null;
   if(s.rewatch){s.rewatch=false;continue;}
   if(behind(state)){await new Promise(r=>setTimeout(r,150));continue;}
   break;
  }catch(e){if(++failures>=6)throw e;await new Promise(r=>setTimeout(r,1200));}
 }}finally{s.watching=false;}
}
async function completed(operation,result){
 if(operation!=='compare')document.getElementById('review-dialog')?.close();
 if(operation==='scan'){const mode=result.mode;s.reports[mode]={...result.report,fresh:true};s.queues[mode].clear();message(`Fresh scan complete: ${result.fileCount} files checked.`);}
 if(operation==='login'){s.selecting=false;s.mediaMap.clear();s.phoneCards.clear();s.liveInfo={};s.cursor=0;s.streamId=0;$('upload-folder').value='';$('preserve-albums').checked=false;showDestination();s.reports={};s.media=[];s.phoneFresh=false;s.phoneSelected.clear();s.queues.all.clear();s.queues.folder.clear();message('Connected to OneDrive.');$('reopen-login').hidden=true;}
 if(operation==='compare'){await drainLive(1000);s.phoneFresh=!!result.complete;let notice=result.fullAccess?'':'Limited gallery access. Allow all photos for a full comparison.';if(result.persistError)notice+=(notice?' ':'')+'Saved comparison status could not be updated: '+result.persistError;message(notice,!!result.persistError);}
 if(operation==='verifyPhoneDelete'){s.confirming=true;const verified=result.verified??result.count,unconfirmed=result.unconfirmed||0;message(unconfirmed?`${verified} backed-up originals verified in OneDrive. ${unconfirmed} unconfirmed files are included because you accepted the risk. Review Android’s deletion confirmation.`:`${verified} originals verified in OneDrive. Review Android’s deletion confirmation.`);try{await api('confirmPhoneDelete',{token:result.token});}catch(e){s.confirming=false;throw e;}}
 if(operation==='delete'){
  const mode=result.mode;s.queues[mode].clear();if(result.scan)s.reports[mode]={...result.scan.report,fresh:true};else if(s.reports[mode])s.reports[mode].fresh=false;
  message(`${result.deletion.deleted?.length||0} copies recycled. ${result.scan?'The folder/view has been scanned again.':''}${result.deletion.error||''}${result.refreshError?' Refresh failed: '+result.refreshError:''}`,!!(result.deletion.error||result.refreshError));
 }
 if(operation==='upload'){
  s.phoneSelected.clear();if(result.comparison){await drainLive(1000);s.phoneFresh=!!result.comparison.complete;}else s.phoneFresh=false;
  showUploadResults(result);
 }
 populateFormats();setScope();render();
}
function showUploadResults(result){
 const outcomes=result.outcomes||[], failed=outcomes.filter(o=>o.status==='error'||o.status==='review');
 const count=status=>outcomes.filter(o=>o.status===status).length;
 const unfinished=Math.max(0,(result.requested||outcomes.length)-outcomes.length);
 message(`Upload finished: ${count('uploaded')} uploaded, ${count('skipped')} already in OneDrive, ${failed.length} need attention${unfinished?`, ${unfinished} not attempted`:''}.${result.refreshError?' Comparison refresh failed: '+result.refreshError:''}`,!!result.refreshError);
 if(!failed.length&&!unfinished)return;
 const dialog=node('dialog'),title=node('h2','','Upload results'),description=node('p','','Other files continued. Review the items below; existing OneDrive files were not overwritten.'),list=node('ul','review-list');
 for(const item of failed)list.append(node('li','',`${item.name}: ${item.message||'Needs review'}`));
 if(unfinished)list.append(node('li','',`${unfinished} files were not attempted. Select them again after refreshing.`));
 const choice=node('label','','For filename conflicts'),policy=node('select');for(const [value,label] of [['fail','Skip and review conflicts'],['rename','Upload a separate copy with a new name']]){const option=node('option','',label);option.value=value;policy.append(option);}policy.value=$('upload-conflict').value;choice.append(policy);const actions=node('div','row'),close=node('button','','Ignore and close'),retry=node('button','primary','Retry eligible files');actions.append(close,retry);dialog.append(title,description,list,choice,actions);document.body.append(dialog);dialog.showModal();dialog.addEventListener('close',()=>dialog.remove(),{once:true});close.onclick=()=>dialog.close();
 const eligible=failed.filter(o=>o.status==='error'&&s.mediaMap.get(o.id)?.status==='missing');retry.disabled=!s.phoneFresh||!eligible.length;
 if(retry.disabled)dialog.append(node('p','muted','Refresh the comparison and select files again before retrying.'));
 retry.onclick=guarded(async()=>{dialog.close();await start('upload',{ids:eligible.map(o=>o.id),destination:result.destination,preserveAlbums:result.preserveAlbums,conflictBehavior:policy.value});});
}
function review(){
 const files=selectionPlans(report().groups,s.queues[s.mode]).flatMap(p=>p.remove);if(!files.length)return;
 const dialog=node('dialog');dialog.id='review-dialog';const title=node('h2','',`Recycle ${files.length} copies?`);dialog.setAttribute('aria-labelledby','review-title');title.id='review-title';
 const text=node('p','','Selected files move to OneDrive’s Recycle Bin and disappear from synced devices. One copy in each group stays. Each file is checked again before deletion.');
 const ul=node('ul','review-list');for(const f of files)ul.append(node('li','selected-line',f.path));
 const status=node('p','muted'),actions=node('div','row'),cancel=node('button','','Cancel'),confirm=node('button','danger','Move to Recycle Bin');actions.append(cancel,confirm);dialog.append(title,text,ul,status,actions);document.body.append(dialog);dialog.showModal();cancel.onclick=()=>dialog.close();dialog.addEventListener('close',()=>dialog.remove(),{once:true});dialog.addEventListener('cancel',e=>{if(s.busy)e.preventDefault();});
 confirm.onclick=guarded(async()=>{
  confirm.disabled=true;cancel.disabled=true;status.textContent='Rechecking and recycling… This window closes when deletion finishes.';
  try{const mode=s.mode,r=report();s.deleteMode=mode;r.fresh=false;s.phoneFresh=false;await start('delete',{mode,revision:r.revision,ids:files.map(f=>f.id),folderId:r.folderId,folderPath:r.folderPath});}catch(e){confirm.disabled=false;cancel.disabled=false;throw e;}
 });
}
function reviewPhoneUpload(){
 const breakdown=phoneSelectionBreakdown(s.media,s.phoneSelected,s.phoneFresh),files=breakdown.uploadable,excluded=breakdown.files.length-files.length;
 if(!files.length)throw new Error('None of the selected files are confirmed missing from OneDrive. Finish the comparison or choose files marked Missing.');
 const dialog=node('dialog');dialog.id='review-dialog';const title=node('h2','',`Upload ${files.length} ${files.length===1?'original':'originals'}?`);dialog.setAttribute('aria-labelledby','review-title');title.id='review-title';
 const text=node('p','',`${bytes(files.reduce((n,f)=>n+f.size,0))} to ${$('upload-folder').value||'OneDrive root'}${$('preserve-albums').checked?' with phone folders such as DCIM/Camera':' directly, without phone folders'}. OneDrive is refreshed first. Your phone files stay in place.${excluded?` ${excluded} other selected ${excluded===1?'file is':'files are'} not confirmed missing and ${excluded===1?'is':'are'} not included.`:''}`);
 const ul=node('ul','review-list');for(const f of files)ul.append(node('li','selected-line',($('preserve-albums').checked?(f.album||''):'')+f.name));
 const status=node('p','muted'),actions=node('div','row'),cancel=node('button','','Cancel'),confirm=node('button','primary','Upload selected originals');actions.append(cancel,confirm);dialog.append(title,text,ul,status,actions);document.body.append(dialog);dialog.showModal();cancel.onclick=()=>dialog.close();dialog.addEventListener('close',()=>dialog.remove(),{once:true});dialog.addEventListener('cancel',e=>{if(s.busy)e.preventDefault();});
 confirm.onclick=guarded(async()=>{
  confirm.disabled=true;cancel.disabled=true;status.textContent='Uploading, then refreshing the comparison…';
  try{dialog.close();window.scrollTo(0,0);s.phoneFresh=false;await start('upload',{ids:files.map(f=>f.id),destination:$('upload-folder').value,preserveAlbums:$('preserve-albums').checked,conflictBehavior:$('upload-conflict').value});}catch(e){confirm.disabled=false;cancel.disabled=false;throw e;}
 });
}
function reviewPhoneDeletion(files){
 if(!files.length)return;
 if(files.length>100){message('Android allows at most 100 phone files per deletion batch. Narrow the selection.',true);return;}
 const backedUp=files.filter(file=>selectablePhone(file,'remove')),unconfirmed=files.filter(file=>!selectablePhone(file,'remove'));
 const dialog=node('dialog');dialog.id='review-dialog';const title=node('h2','',`Delete ${files.length} ${files.length===1?'file':'files'} from this phone?`);
 const summary=node('div','selection-summary');
 summary.append(node('p','',`${backedUp.length} backed-up ${backedUp.length===1?'file':'files'}: rehashed and verified in OneDrive before deletion.`));
 if(unconfirmed.length)summary.append(node('p','error',`${unconfirmed.length} ${unconfirmed.length===1?'file is':'files are'} not confirmed in OneDrive and may be the only ${unconfirmed.length===1?'copy':'copies'}.`));
 summary.append(node('p','','Android asks you to confirm deletion from the phone. OneDrive copies are never deleted by this action.'));
 const list=node('ul','review-list'),cancel=node('button','','Cancel'),confirm=node('button','danger',unconfirmed.length?`Delete ${files.length} phone files`:'Verify backups & continue'),actions=node('div','row');
 for(const file of files){const state=file.status==='uploaded'&&!selectablePhone(file,'remove')?(file.locationStripped?'OneDrive copy has no location data':'Old result, not rechecked'):({uploaded:'Backed up',missing:'Not uploaded',possible:'Possible copy',unknown:'Needs review',pending:'Checking',hashing:'Checking'})[file.status]||file.status;list.append(node('li','',`${(file.album||'')+file.name} — ${state}`));}
 actions.append(cancel,confirm);dialog.append(title,summary,list);document.body.append(dialog);
 if(unconfirmed.length){
  const acceptance=node('input');acceptance.type='checkbox';const risk=node('label','check-option');risk.append(acceptance,document.createTextNode(`I understand ${unconfirmed.length} selected ${unconfirmed.length===1?'file is':'files are'} not confirmed in OneDrive and may be permanently lost.`));dialog.append(risk);confirm.disabled=true;acceptance.onchange=()=>{confirm.disabled=!acceptance.checked;};
 }
 dialog.append(actions);dialog.showModal();dialog.addEventListener('close',()=>dialog.remove(),{once:true});cancel.onclick=()=>dialog.close();
 confirm.onclick=guarded(async()=>{dialog.close();if(s.busy){message('Saving comparison progress before verifying selected originals…');await api('cancel');while(s.watching)await new Promise(resolve=>setTimeout(resolve,100));}s.phoneFresh=false;await start('verifyPhoneDelete',{ids:files.map(f=>f.id),allowUnconfirmed:unconfirmed.length>0});});
}
for(const mode of ['all','folder','phone'])$(`tab-${mode}`).onclick=guarded(()=>changeMode(mode));
$('login').onclick=guarded(()=>start('login'));$('reopen-login').onclick=guarded(()=>api('openLogin'));$('permission').onclick=guarded(()=>api('permissions'));
$('reconnect').onclick=guarded(()=>{$('preferences').close();return start('login');});
$('scan-report').onclick=guarded(showScanReport);$('phone-scan-report').onclick=guarded(showScanReport);
$('include-shared').onchange=guarded(async()=>{const enabled=$('include-shared').checked;const result=await api('setShared',{enabled});s.includeShared=!!result.includeShared;$('include-shared').checked=s.includeShared;s.phoneFresh=false;message(s.includeShared?'Shared folders will be included after the next refresh. They remain match-only.':'Shared folders will be excluded after the next refresh.');});
$('browse-upload').onclick=guarded(chooseUploadFolder);$('reset-filters').onclick=()=>{for(const id of filterIds)$(id).value=defaultFilter(id);s.page=0;render();};
$('compare').onclick=guarded(async()=>{s.phoneFresh=false;await start('compare');});
$('scan-folder').onclick=guarded(async()=>{s.lastScanMode='folder';const f=currentFolder();if(s.reports.folder)s.reports.folder.fresh=false;await start('scan',{mode:'folder',folderId:f.id,folderPath:f.path});});
$('folder-up').onclick=guarded(async()=>{s.folder.pop();await browse();});
$('rescan').onclick=guarded(async()=>{if(s.mode==='phone'){s.phoneFresh=false;await start('compare');return;}const mode=s.mode;s.lastScanMode=mode;const r=report();if(r)r.fresh=false;const f=r?{id:r.folderId,path:r.folderPath}:currentFolder();await start('scan',{mode,folderId:mode==='folder'?f.id:'',folderPath:mode==='folder'?f.path:''});});
$('select-mode').onclick=()=>{s.selecting=!s.selecting;render();};
$('mark').onclick=guarded(()=>{const items=filtered();if(s.mode==='phone'){for(const f of items)s.phoneSelected.add(f.id);s.selecting=true;}else markExtras(items,s.queues[s.mode],$('keep').value);render();});
for(const button of $('status-chips').querySelectorAll('button'))button.onclick=()=>{$('status-filter').value=button.dataset.status;s.page=0;render();};
$('clear').onclick=()=>{if(s.mode==='phone')s.phoneSelected.clear();else s.queues[s.mode].clear();render();};$('review').onclick=guarded(review);
let filterTimer;
for(const id of filterIds)$(id).addEventListener('input',()=>{
 clearTimeout(filterTimer);s.page=0;
 if(['search','min','max'].includes(id))filterTimer=setTimeout(guarded(render),160);
 else guarded(render)();
});
const pageCount=()=>Math.max(1,Math.ceil(filtered().length/(s.mode==='phone'?60:12))),showPage=page=>{s.page=Math.max(0,Math.min(page,pageCount()-1));render();$('results').scrollIntoView();};
$('first').onclick=()=>showPage(0);$('previous').onclick=()=>showPage(s.page-1);$('next').onclick=()=>showPage(s.page+1);$('last').onclick=()=>showPage(pageCount()-1);$('stop').onclick=guarded(()=>api('cancel'));
window.appBack=()=>{const d=[...document.querySelectorAll('dialog[open]')].at(-1);if(d){if(!s.busy||d.id!=='review-dialog')d.close();return;}else if(s.mode==='folder'&&s.folder.length&&!s.busy){s.folder.pop();guarded(browse)();}else if(s.mode!=='phone')guarded(()=>changeMode('phone'))();else return 'home';};
window.appResume=guarded(async()=>{await poll();if(!s.watching)await watch();});
window.phoneDeleteResult=guarded(async removed=>{s.confirming=false;s.phoneSelected.clear();s.selecting=false;s.phoneFresh=false;s.rewatch=true;message(removed?'Phone copies removed. Refreshing your gallery…':'Phone deletion cancelled. Refreshing the comparison…');setBusy(true);if(!s.watching)await watch();});
async function autoCompare(){
 const state=await poll(),job=state.job||{};
 if(!state.signedIn||!state.permissions.full||job.status==='running'||s.autoCompareStarted)return;
 if(job.operation==='compare'&&job.status==='complete')return;
 s.autoCompareStarted=true;
 await start('compare');
}
guarded(async()=>{await poll();await changeMode('phone');await watch();await autoCompare();})();
