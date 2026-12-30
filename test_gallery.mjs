import test from 'node:test';
import assert from 'node:assert/strict';
import {filterPhone,mediaDate,extraCloudFilters,dateRange,mergeLiveRows,selectablePhone,phoneSelectionBreakdown,elapsedSeconds,networkPauseError} from './app/src/main/assets/gallery-model.mjs';
const f={search:'',type:'all',min:'',max:'',sort:'newest',format:'all','status-filter':'all','date-from':'','date-to':''};
const rows=[{id:'a',name:'old.jpg',album:'DCIM/',type:'image',status:'missing',size:100,taken:new Date(2026,9,1,12).getTime(),modified:1},{id:'b',name:'new.mp4',album:'Movies/',type:'video',status:'uploaded',size:200,taken:new Date(2026,9,2,23,59).getTime(),modified:2},{id:'c',name:'same.jpg',album:'DCIM/',type:'image',status:'unknown',size:300,taken:0,modified:new Date(2026,9,3,0,0).getTime()/1000}];
test('date search includes the full end date and prefers captured date',()=>{
 assert.deepEqual(filterPhone(rows,{...f,'date-from':'2026-10-01','date-to':'2026-10-02'}).map(r=>r.id),['b','a']);
 assert.equal(mediaDate(rows[2]),rows[2].modified*1000);
 assert.throws(()=>dateRange({...f,'date-from':'2026-10-03','date-to':'2026-10-02'}));
});
test('status, type, extension, date and size combine without changing source',()=>{
 assert.deepEqual(filterPhone(rows,{...f,type:'image',format:'jpg','status-filter':'missing',search:'dcim',min:'0.0001',max:'0.0001'}).map(r=>r.id),['a']);
 assert.deepEqual(rows.map(r=>r.id),['a','b','c']);
});
test('phone sorting supports oldest, newest, sizes and names',()=>{
 for(const [sort,expected] of [['oldest','abc'],['newest','cba'],['size','cba'],['smallest','abc'],['name','bac']])assert.equal(filterPhone(rows,{...f,sort}).map(r=>r.id).join(''),expected);
});
test('cloud date filtering retains groups with a matching file',()=>{
 const groups=[{id:'x',size:100,files:[rows[0],rows[1]]},{id:'y',size:300,files:[rows[2]]}];
 assert.deepEqual(extraCloudFilters(groups,{...f,'date-to':'2026-10-02',format:'mp4'}).map(g=>g.id),['x']);
});
test('live batches replace provisional records and reset on a new comparison',()=>{
 const store=new Map();mergeLiveRows(store,{id:1,cursor:1,rows:[{id:'a',version:1,status:'pending'}]},0);
 mergeLiveRows(store,{id:1,cursor:2,rows:[{id:'a',version:2,status:'uploaded'}]},1);
 mergeLiveRows(store,{id:1,cursor:1,rows:[{id:'a',version:1,status:'pending'}]},1);assert.equal(store.get('a').status,'uploaded');
 mergeLiveRows(store,{id:2,cursor:1,rows:[{id:'b',version:1,status:'pending'}]},1);
 assert.equal(store.get('b').status,'pending');
});
test('a new comparison keeps rows visible while replacements stream, then prunes the missing',()=>{
 const store=new Map();
 mergeLiveRows(store,{id:1,cursor:2,rows:[{id:'a',version:1,status:'missing'},{id:'b',version:2,status:'uploaded'}],complete:true,hasMore:false},0);
 assert.deepEqual([...store.keys()],['a','b']);
 mergeLiveRows(store,{id:2,cursor:1,rows:[{id:'a',version:1,status:'pending'}],complete:false,hasMore:true},1);
 assert.deepEqual([...store.keys()],['a','b'],'rows stay visible during the refresh');
 assert.equal(store.get('a').status,'pending','republished rows update even with lower versions');
 mergeLiveRows(store,{id:2,cursor:2,rows:[{id:'a',version:2,status:'uploaded'}],complete:true,hasMore:false},2);
 assert.deepEqual([...store.keys()],['a'],'rows missing from a completed comparison are pruned');
 assert.equal(store.get('a').status,'uploaded');
});
test('incomplete or partial streams never prune rows',()=>{
 const store=new Map();
 mergeLiveRows(store,{id:1,cursor:1,rows:[{id:'a',version:1,status:'missing'}],complete:true,hasMore:false},0);
 mergeLiveRows(store,{id:2,cursor:1,rows:[],complete:false,hasMore:false},1);
 assert.deepEqual([...store.keys()],['a'],'unfinished comparison keeps every row');
 mergeLiveRows(store,{id:2,cursor:1,rows:[],complete:true,hasMore:true},2);
 assert.deepEqual([...store.keys()],['a'],'a partial final batch keeps every row');
 mergeLiveRows(store,{id:2,cursor:2,rows:[],complete:true,hasMore:false},2);
 assert.deepEqual([...store.keys()],[],'fully streamed finished comparison prunes rows that were not republished');
});


test('network scan failures are resumable but user pauses and uploads are not',()=>{
 assert.equal(networkPauseError({status:'error',operation:'scan',message:'Microsoft could not be reached. Check your connection and refresh before retrying'})?.operation,'scan');
 assert.equal(networkPauseError({status:'error',operation:'compare',message:'unexpected EOF'})?.operation,'compare');
 assert.equal(networkPauseError({status:'error',operation:'scan',message:'Scan paused; continue comparison to resume saved progress'}),null);
 assert.equal(networkPauseError({status:'error',operation:'upload',message:'Microsoft could not be reached'}),null);
 assert.equal(networkPauseError({status:'running',operation:'scan',message:'Microsoft could not be reached'}),null);
});

test('job elapsed time uses the service start timestamp',()=>{
 assert.equal(elapsedSeconds(100000,40000),60);
 assert.equal(elapsedSeconds(100000,0),0);
 assert.equal(elapsedSeconds(100000,120000),0);
});

test('upload and verified-removal eligibility rules',()=>{
 assert.equal(selectablePhone({status:'uploaded',provisional:true},'remove',true),true);
 assert.equal(selectablePhone({status:'uploaded'},'remove',false),true);
 assert.equal(selectablePhone({status:'missing',provisional:true},'upload',true),false);
 assert.equal(selectablePhone({status:'uploaded'},'remove',true),true);
 assert.equal(selectablePhone({status:'uploaded',locationStripped:true},'remove',true),false,'redacted-location matches never authorize deletion');
 assert.equal(selectablePhone({status:'uploaded',persisted:true},'remove',true),false,'persisted uploaded status requires a fresh comparison before deletion');
 assert.equal(selectablePhone({status:'missing',persisted:true},'upload',true),false,'persisted missing status requires a fresh comparison before upload');
 assert.equal(selectablePhone({status:'missing'},'upload',true),true);
 for(const status of ['pending','hashing','unknown','possible'])for(const action of ['upload','remove'])assert.equal(selectablePhone({status},action,true),false);
});
test('mixed phone selections expose uploadable, backed-up and unconfirmed counts',()=>{
 const breakdown=phoneSelectionBreakdown(rows,new Set(['a','b','c']),true);
 assert.deepEqual(breakdown.files.map(r=>r.id),['a','b','c']);
 assert.deepEqual(breakdown.uploadable.map(r=>r.id),['a']);
 assert.deepEqual(breakdown.backedUp.map(r=>r.id),['b']);
 assert.deepEqual(breakdown.unconfirmed.map(r=>r.id),['a','c']);
 assert.equal(phoneSelectionBreakdown(rows,new Set(['a']),false).uploadable.length,0);
 assert.equal(phoneSelectionBreakdown(rows,new Set(['missing-id']),true).files.length,0);
});
test('possible matches have their own phone filter',()=>{
 const rows=[{id:'a',name:'a.jpg',size:1,status:'possible',modified:1},{id:'b',name:'b.jpg',size:1,status:'missing',modified:1}];
 assert.deepEqual(filterPhone(rows,{...f,'status-filter':'possible'}).map(row=>row.id),['a']);
 assert.deepEqual(filterPhone(rows,{...f,'status-filter':'missing'}).map(row=>row.id),['b']);
});

test('checking filter includes pending originals and actively hashing originals',()=>{
 assert.equal(filterPhone([{...rows[0],status:'pending'},{...rows[1],status:'hashing'},{...rows[2],status:'uploaded'}],{...f,'status-filter':'pending'}).length,2);
});
