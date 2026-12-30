"""Isolated browser fixture. No OneDrive connection, credentials, uploads, or deletions."""
from http.server import ThreadingHTTPServer, SimpleHTTPRequestHandler
from pathlib import Path

assets = Path(__file__).parent/'app/src/main/assets'
MOCK = r'''
(()=>{
const cmp={rows:new Map(),version:0,id:0,complete:false};
window.qaJob={status:'idle'};window.qaRows=1500;
const params=new URLSearchParams(location.search);
function counts(){const c={};for(const r of cmp.rows.values())c[r.status]=(c[r.status]||0)+1;return c;}
function info(){return{id:cmp.id,version:cmp.version,total:cmp.rows.size,complete:cmp.complete,fullAccess:true,counts:counts()};}
function publish(row){
 const key=row.id,previous=cmp.rows.get(key);
 if(previous&&row.status==='pending'&&previous.status==='pending'&&!!previous.provisional===!!row.provisional&&!row.message&&!previous.message)return;
 const copy={...row};delete copy.hash;delete copy.hashError;
 if(previous){copy.version=previous.version||0;if(JSON.stringify(copy)===JSON.stringify(previous))return;}
 copy.version=++cmp.version;cmp.rows.delete(key);cmp.rows.set(key,copy);
}
function makeRows(n){
 const rows=[],albums=['DCIM/Camera/','DCIM/Screenshots/','Movies/','Pictures/WhatsApp/','Download/'];
 for(let i=0;i<n;i++){
  const video=i%7===3,uploaded=i%5===0,unknown=!uploaded&&i%11===4;
  rows.push({id:'content://media/external/file/'+(10000+i),name:(video?'VID':'IMG')+'_'+String(10000+i).slice(1)+(video?'.mp4':'.jpg'),album:albums[i%albums.length],size:2500000+(i%97)*100000,modified:1793000000+i*3600,taken:0,type:video?'video':'image',width:4032,height:3024,status:uploaded?'uploaded':unknown?'unknown':'missing',matches:uploaded?[{path:'OneDrive/'+i+'.jpg',webUrl:'https://onedrive.live.com/'}]:[],provisional:false});
 }
 return rows;
}
window.qaBegin=(n=window.qaRows)=>{cmp.rows.clear();cmp.version=0;cmp.id=Date.now()+Math.random();cmp.complete=false;for(const row of makeRows(n))publish({...row,status:'pending',provisional:true});};
window.qaFinish=(ok=true)=>{
 for(const row of [...cmp.rows.values()])publish({...row,status:(row.version%5===0)?'uploaded':(row.version%11===4?'unknown':'missing'),provisional:false});
 cmp.complete=ok;window.qaJob={status:ok?'complete':'error',operation:'compare',message:ok?'Done':'Paused. Continue comparison to resume the saved cloud scan.'};
};
function updates(since){
 const changed=[];let cursor=since,more=false;
 for(const row of cmp.rows.values())if(row.version>since){if(changed.length>=300){more=true;break;}changed.push(row);cursor=row.version;}
 return{...info(),rows:changed,cursor,hasMore:more};
}
if(params.get('job')==='scanning'){
 window.qaScan={phase:'indexing',files:1200,pages:3,resuming:false,incremental:false};
 setInterval(()=>{if(window.qaScan.files<8000){window.qaScan.files+=137;window.qaScan.pages+=1;}else{window.qaScan.phase='verifying';window.qaScan.files=45290;window.qaScan.verifyFolders=(window.qaScan.verifyFolders||0)+3;}},700);
 window.qaRows=Number(params.get('rows'))||1500;qaBegin(window.qaRows);qaFinish(true);
 window.qaJob={status:'running',operation:'scan',message:'Reading OneDrive file checksums…'};
}else if(params.get('rows')!=='0'){window.qaRows=Number(params.get('rows'))||1500;qaBegin(window.qaRows);qaFinish(true);if(params.get('persisted')==='1')for(const row of [...cmp.rows.values()])publish({...row,persisted:true,statusAsOf:Date.now()-86400000});if(params.get('possible')==='1')for(const row of [...cmp.rows.values()].filter((_,i)=>i%5===0))publish({...row,status:'possible',provisional:false,message:'A same-name OneDrive copy has matching capture details but different bytes',possible:[{path:'Backup/'+row.name,webUrl:'https://example.invalid/possible'}]});window.qaJob=params.get('cold')==='1'?{status:'idle'}:{status:params.get('job')||'complete',operation:'compare',message:params.get('job')==='error'?'Paused. Continue comparison to resume the saved cloud scan.':'Done'};}
if(params.get('neterr')==='1')window.qaJob={status:'error',operation:'scan',message:'Microsoft could not be reached. Check your connection and refresh before retrying',resumeBody:{mode:'all'},startedAt:Date.now()-5000};if(params.get('offline')==='1')window.qaOnline=false;
window.Native={request(id,op,json){const body=JSON.parse(json);let value={ok:true};
 if(op==='status')value={signedIn:true,permissions:{full:true,originals:true},login:{status:'idle'},indexComplete:true,online:window.qaOnline!==false,scan:window.qaScan||{phase:'complete',files:45290,pages:91,resuming:false},comparison:info(),job:window.qaJob};
 if(op==='start'){window.qaOperation=body.operation;window.qaLastStart=body;if(body.operation==='compare'){qaBegin();window.qaJob={status:'running',operation:'compare',message:'Comparing while OneDrive metadata arrives…',done:0,total:cmp.rows.size};clearTimeout(window.qaFinishTimer);window.qaFinishTimer=setTimeout(()=>qaFinish(true),700);}else window.qaJob={status:'running',operation:body.operation,message:'Working…'};document.getElementById('notice').textContent='Started '+body.operation+' (test fixture)';value={ok:true};}
 if(op==='comparison')value=updates(Number(body.since)||0);
 if(op==='result')value=window.qaOperation==='verifyPhoneDelete'?{count:2,verified:1,unconfirmed:1,token:'qa-token'}:{...info(),streamed:true};
 if(op==='folders')value={folders:body.id?[]:[{id:'photos',name:'Photos'},{id:'archive',name:'Archive'}]};
 if(op==='scanReport')value={complete:true,verificationPending:false,includeShared:false,updated:'2026-12-29T19:00:00Z',verified:'2026-12-29T19:04:00Z',lastError:'',folders:18,files:45290,photos:43010,videos:2280,noChecksum:3,excluded:[{name:'Personal Vault',reason:'Personal Vault is excluded for safety'},{name:'Family Photos',reason:'Shared folder skipped by the shared-folder setting'}],excludedTotal:2,orphans:[],topFolders:[{name:'Camera backup',folders:8,files:39000,photos:37000,videos:2000,noChecksum:1},{name:'(OneDrive root)',folders:0,files:120,photos:100,videos:20,noChecksum:2}]};
 if(op==='explainMatch')value={scanComplete:true,sameSize:1,sameSizeCandidates:[{path:'Camera backup/IMG_0001.jpg',size:2500000,checksum:'QuickXor checksum differs'}],sameName:1,sameNameFiles:[{path:'Archive/IMG_0001.jpg',size:2400000,checksum:'Cloud checksum is missing or uses another algorithm'}]};
 if(op==='preview'){document.getElementById('notice').textContent='Preview requested for '+body.id+' (test fixture)';}
 if(op==='confirmPhoneDelete'){window.qaConfirmDelete=body;document.getElementById('notice').textContent='Android deletion confirmation requested (test fixture)';}
 if(op==='cancel'){if(window.qaJob.operation==='compare')qaFinish(false);else window.qaJob={status:'error',operation:window.qaJob.operation,message:'Stopped'};}
 setTimeout(()=>window.nativeResult(id,JSON.stringify(value)),5);
}};
})();
'''
class Handler(SimpleHTTPRequestHandler):
 def do_GET(self):
  path=self.path.split('?')[0]
  if path=='/qa-native.js':data=MOCK.encode();mime='text/javascript'
  elif path.startswith('/thumb/'):
   data=b'<svg xmlns="http://www.w3.org/2000/svg" width="480" height="320"><defs><linearGradient id="g" x2="1" y2="1"><stop stop-color="#aed6bc"/><stop offset="1" stop-color="#3d746c"/></linearGradient></defs><rect width="480" height="320" fill="url(#g)"/><circle cx="370" cy="75" r="37" fill="#f7df98"/><path d="M0 320L145 125L280 320M150 320L330 160L480 320" fill="#285e4f"/></svg>';mime='image/svg+xml'
  else:
   name='index.html' if path=='/' else path.lstrip('/')
   if '/' in name or not (assets/name).is_file():self.send_error(404);return
   data=(assets/name).read_bytes();mime='text/html' if name.endswith('.html') else 'text/css' if name.endswith('.css') else 'text/javascript'
   if name=='index.html':data=data.replace(b'<script type="module"',b'<script src="qa-native.js"></script><script type="module"')
  self.send_response(200);self.send_header('Content-Type',mime);self.send_header('Cache-Control','no-store');self.end_headers();self.wfile.write(data)
 def log_message(self,*args):pass
if __name__=='__main__':
 server=ThreadingHTTPServer(('127.0.0.1',56609),Handler);print('Android UI fixture: http://127.0.0.1:56609/',flush=True);server.serve_forever()
