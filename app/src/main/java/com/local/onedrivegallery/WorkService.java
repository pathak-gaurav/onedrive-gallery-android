package com.local.onedrivegallery;

import android.app.*;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.os.*;
import org.json.JSONArray;
import org.json.JSONObject;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

public final class WorkService extends Service {
 static final Object lock=new Object();
 static JSONObject job=new JSONObject(),result=new JSONObject();
 static volatile boolean stopped;
 static boolean reserved;
 private static final ExecutorService worker=Executors.newSingleThreadExecutor();
 private PowerManager.WakeLock wake;
 private long lastNotification;
 static JSONObject snapshot(){synchronized(lock){try{return new JSONObject(job.toString());}catch(Exception e){return new JSONObject();}}}
 static JSONObject output(){synchronized(lock){try{return new JSONObject(result.toString());}catch(Exception e){return new JSONObject();}}}
 static boolean reserve(String operation)throws Exception{return reserve(operation,new JSONObject());}
 static boolean reserve(String operation,JSONObject request)throws Exception{synchronized(lock){if(reserved)return false;reserved=true;stopped=false;job=new JSONObject().put("operation",operation).put("status","running").put("message","Starting…").put("done",0).put("total",0).put("startedAt",System.currentTimeMillis());if(java.util.Set.of("scan","compare").contains(operation))job.put("resumeBody",new JSONObject(request.toString()));result=new JSONObject();return true;}}
 static void failedStart(){synchronized(lock){reserved=false;try{job.put("status","error").put("message","Android could not start the task. Open the app and try again.");}catch(Exception ignored){}}}
 void progress(String message,int done,int total){synchronized(lock){try{job.put("message",message).put("done",done).put("total",total);}catch(Exception ignored){}}notifyProgress(message);}
 void notifyProgress(String message){if(SystemClock.elapsedRealtime()-lastNotification<1000)return;lastNotification=SystemClock.elapsedRealtime();try{getSystemService(NotificationManager.class).notify(1,notification(message));}catch(Exception ignored){}}
 private boolean includeShared(){return getSharedPreferences("gallery-settings",MODE_PRIVATE).getBoolean("includeShared",false);}
 private JSONObject scanBody(JSONObject body)throws Exception{return body.put("includeShared",includeShared());}
 private static boolean restoreAttempted;
 static synchronized void restoreComparison(android.content.Context context){
  synchronized(lock){if(reserved)return;}
  if(restoreAttempted||!LiveComparison.empty())return;
  restoreAttempted=true;
  try{
   if(!Gallery.hasSavedComparison(context))return;
   JSONArray rows=Gallery.media(context);Gallery.applySavedComparison(context,rows);LiveComparison.restore(rows,Gallery.full(context));
  }catch(Exception ignored){}
 }
 Notification notification(String message){
  PendingIntent open=PendingIntent.getActivity(this,0,new Intent(this,MainActivity.class),PendingIntent.FLAG_IMMUTABLE|PendingIntent.FLAG_UPDATE_CURRENT);
  return new Notification.Builder(this,"work").setContentTitle("OneDrive Gallery").setContentText(message).setSmallIcon(android.R.drawable.ic_menu_gallery).setContentIntent(open).setOngoing(true).build();
 }
 @Override public int onStartCommand(Intent intent,int flags,int startId){
  getSystemService(NotificationManager.class).createNotificationChannel(new NotificationChannel("work","Scans and uploads",NotificationManager.IMPORTANCE_LOW));
  startForeground(1,notification("Working…"),ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
  wake=((PowerManager)getSystemService(POWER_SERVICE)).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK,"OneDriveGallery:work");wake.acquire(6*60*60*1000L);
  worker.execute(()->{
   try{
    if(intent==null)throw new Exception("Interrupted. Start this operation again.");
    Engine.init(this);Engine.call("resetCancel");String operation=intent.getStringExtra("operation");JSONObject body=new JSONObject(intent.getStringExtra("body"));JSONObject value;
    switch(operation){
     case "login":
      Engine.call("login");while(true){if(stopped)throw new Exception("Sign-in stopped");JSONObject s=Engine.call("status").getJSONObject("login");if(s.optString("status").equals("error"))throw new Exception(s.optString("error"));if(s.optString("status").equals("complete"))break;progress("Finish Microsoft sign-in in your browser",0,0);Thread.sleep(1000);}value=new JSONObject().put("signedIn",true);break;
     case "scan":progress("Reading OneDrive file checksums…",0,0);value=Engine.call("scan",scanBody(body));break;
     case "compare":value=compare(true);break;
     case "verifyPhoneDelete":value=verifyPhoneDelete(body);break;
     case "delete":
      progress("Rechecking and recycling selected copies…",0,0);JSONObject removed=Engine.raw("delete",body);
      synchronized(lock){job.put("deletionDone",true);}
      progress("Refreshing this OneDrive view…",0,0);Engine.call("resetCancel");value=new JSONObject().put("deletion",removed).put("mode",body.getString("mode"));
      try{value.put("scan",Engine.call("scan",scanBody(body)));}catch(Exception e){value.put("refreshError",e.getMessage());}break;
     case "upload":value=upload(body);break;
     default:throw new Exception("Unknown operation");
    }
    synchronized(lock){result=value;job.put("status","complete").put("message","Done");}
   }catch(Exception e){LiveComparison.finish(false);synchronized(lock){try{job.put("status","error").put("message",e.getMessage()==null?"Operation interrupted":e.getMessage());}catch(Exception ignored){}}}
   finally{synchronized(lock){reserved=false;}if(wake!=null&&wake.isHeld())wake.release();stopForeground(STOP_FOREGROUND_REMOVE);stopSelf(startId);}
  });return START_NOT_STICKY;
 }
 JSONObject compare(boolean refresh)throws Exception{
  progress("Reading local photos and videos…",0,0);JSONArray rows=Gallery.media(this);boolean full=Gallery.full(this);Gallery.applySavedComparison(this,rows);LiveComparison.begin(rows,full);
  Engine.call("invalidateIndex");ExecutorService cloudWorker=Executors.newSingleThreadExecutor();java.util.concurrent.Future<JSONObject> cloud=cloudWorker.submit(()->Engine.call("scan",scanBody(new JSONObject().put("mode","all"))));long seen=-1;
  HashQueue hashing=new HashQueue();java.util.Map<String,Long> matchedVersions=new java.util.HashMap<>();boolean cloudChecked=false,finalPass=false;
  try{
   while(true){
    if(stopped)throw new Exception("Comparison stopped");
    boolean done=cloud.isDone();JSONObject index=Engine.call("indexState");long scanVersion=index.getLong("version");
    if(!finalPass&&scanVersion!=seen){seen=scanVersion;cheapMatchPass(rows,scanVersion,false,hashing,matchedVersions);}
    if(done&&!cloudChecked){
     try{cloud.get();}catch(java.util.concurrent.ExecutionException e){throw new Exception(e.getCause().getMessage());}
     cloudChecked=true;
    }
    if(cloudChecked&&!finalPass){finalPass=true;cheapMatchPass(rows,seen,true,hashing,matchedVersions);}
    if(!hashing.empty()){
     if(stopped)throw new Exception("Comparison stopped");
     JSONObject row=hashing.poll();progress("Checking originals "+hashing.done+" of "+hashing.total+": "+row.getString("name"),hashing.done,hashing.total);
     processHashRow(row,finalPass);hashing.processed(row);progress("Checking originals "+hashing.done+" of "+hashing.total,hashing.done,hashing.total);
     continue;
    }
    if(finalPass){
     LiveComparison.finish(true);progress("Comparison complete",rows.length(),rows.length());
     long comparedAt=System.currentTimeMillis();JSONObject finished=LiveComparison.info().put("streamed",true).put("comparedAt",comparedAt);
     try{Gallery.saveComparison(this,rows,comparedAt,full);}catch(Exception e){finished.put("persistError",e.getMessage());}
     return finished;
    }
    JSONObject info=LiveComparison.info();progress("Comparing while OneDrive metadata arrives…",info.getJSONObject("counts").optInt("uploaded"),rows.length());
    Thread.sleep(100);
   }
  }finally{if(!cloud.isDone()){Engine.call("cancel");try{cloud.get(10,java.util.concurrent.TimeUnit.SECONDS);}catch(Exception ignored){}}cloudWorker.shutdown();}
 }
 private void cheapMatchPass(JSONArray rows,long scanVersion,boolean finalPass,HashQueue hashing,java.util.Map<String,Long> matchedVersions)throws Exception{
  for(int start=0;start<rows.length();start+=200){
   java.util.ArrayList<JSONObject> batchRows=new java.util.ArrayList<>();JSONArray files=new JSONArray();
   for(int i=start;i<Math.min(rows.length(),start+200);i++){
    JSONObject row=rows.getJSONObject(i);String id=row.getString("id");
    if(!finalPass){
     if("uploaded".equals(row.optString("status"))&&!row.optBoolean("persisted"))continue;
     if(scanVersion==matchedVersions.getOrDefault(id,Long.MIN_VALUE))continue;
    }
    batchRows.add(row);files.put(new JSONObject().put("size",row.getLong("size")).put("hash",row.optString("hash")).put("hashType",row.optString("hashType","quickxor")).put("name",row.optString("name")).put("taken",row.optLong("taken")).put("width",row.optInt("width")).put("height",row.optInt("height")));
   }
   if(batchRows.isEmpty())continue;
   JSONArray matches=Engine.call("matchBatch",new JSONObject().put("files",files)).getJSONArray("matches");
   for(int i=0;i<batchRows.size();i++){
    JSONObject row=batchRows.get(i),match=matches.getJSONObject(i);String algorithm=row.optString("hashType","quickxor");
    row.remove("message");row.remove("hashType");row.remove("locationStripped");row.remove("persisted");row.remove("statusAsOf");
    if(row.has("hashError"))row.put("status","unknown").put("message",row.getString("hashError")).put("matches",new JSONArray()).put("provisional",!finalPass);
    else if(needsHashWork(match,finalPass)){
     hashing.offer(row);row.put("status","hashing").put("matches",new JSONArray()).put("provisional",true);
    }else{
     hashing.remove(row);applyMatch(row,match,finalPass,algorithm);
    }
    matchedVersions.put(row.getString("id"),scanVersion);LiveComparison.publish(row);
   }
  }
 }
 private static boolean needsHashWork(JSONObject match,boolean finalPass){
  String status=match.optString("status");
  return "hash".equals(status)||"sha1".equals(status)||(finalPass&&!"uploaded".equals(status)&&(match.optInt("sameSize")>0||match.optInt("sameName")>0));
 }
 private void processHashRow(JSONObject row,boolean finalPass)throws Exception{
  row.remove("message");row.remove("hashType");row.remove("locationStripped");row.remove("persisted");row.remove("statusAsOf");
  row.put("status","hashing").put("matches",new JSONArray()).put("provisional",true);LiveComparison.publish(row);
  String algorithm="quickxor";
  try{
   if(row.has("hashError"))throw new Exception(row.getString("hashError"));
   if(row.optString("hash").isEmpty()){
    try{row.put("hash",Gallery.cachedHash(this,row));}catch(Exception e){row.put("hashError",e.getMessage());throw e;}
   }
   JSONObject match=Engine.call("match",matchRequest(row,row.getString("hash"),"quickxor"));
   if(match.getString("status").equals("sha1")){
    if(row.optString("sha1").isEmpty()){
     try{row.put("sha1",Gallery.cachedSHA1(this,row));}catch(Exception e){row.put("hashError",e.getMessage());throw e;}
    }
    JSONObject sha1Match=Engine.call("match",matchRequest(row,row.getString("sha1"),"sha1"));
    match=sha1Match;if(sha1Match.getString("status").equals("uploaded"))algorithm="sha1";
   }
   if(finalPass&&!match.getString("status").equals("uploaded")&&(match.optInt("sameSize")>0||match.optInt("sameName")>0)){
    try{
     JSONObject redacted=Gallery.cachedRedactedHash(this,row);
     JSONObject redactedMatch=Engine.call("match",matchRequest(row,redacted.getString("hash"),"quickxor",redacted.getLong("size")));
     if(redactedMatch.getString("status").equals("uploaded")){match=redactedMatch;algorithm="";row.put("locationStripped",true);}
    }catch(Exception e){row.put("redactedHashError",e.getMessage());}
   }
   applyMatch(row,match,finalPass,algorithm);
  }catch(Exception e){row.put("status","unknown").put("message",e.getMessage()).put("provisional",!finalPass);}
  LiveComparison.publish(row);
 }
 private static JSONObject matchRequest(JSONObject row,String hash,String algorithm)throws Exception{return matchRequest(row,hash,algorithm,row.getLong("size"));}
 private static JSONObject matchRequest(JSONObject row,String hash,String algorithm,long size)throws Exception{
  return new JSONObject().put("size",size).put("hash",hash).put("hashType",algorithm).put("name",row.optString("name")).put("taken",row.optLong("taken")).put("width",row.optInt("width")).put("height",row.optInt("height"));
 }
 private static void applyMatch(JSONObject row,JSONObject match,boolean finalPass,String algorithm)throws Exception{
  row.put("status",match.getString("status")).put("matches",match.optJSONArray("matches")==null?new JSONArray():match.getJSONArray("matches")).put("provisional",!finalPass);
  if(match.has("message"))row.put("message",match.getString("message"));
  if("uploaded".equals(row.optString("status"))&&!row.optBoolean("locationStripped"))row.put("hashType",algorithm);
 }
 private static final class HashQueue {
  final java.util.PriorityQueue<JSONObject> rows=new java.util.PriorityQueue<>((a,b)->{
   int size=Long.compare(a.optLong("size"),b.optLong("size"));return size!=0?size:a.optString("id").compareTo(b.optString("id"));
  });
  final java.util.Set<String> queued=new java.util.HashSet<>(),everQueued=new java.util.HashSet<>(),processedRows=new java.util.HashSet<>();
  int total,done;
  boolean offer(JSONObject row){
   String id=row.optString("id");if(!queued.add(id))return false;
   rows.add(row);if(everQueued.add(id))total++;return true;
  }
  boolean remove(JSONObject row){String id=row.optString("id");boolean was=queued.remove(id);if(was)rows.remove(row);return was;}
  JSONObject poll(){JSONObject row=rows.poll();if(row!=null)queued.remove(row.optString("id"));return row;}
  void processed(JSONObject row){if(processedRows.add(row.optString("id")))done++;}
  boolean empty(){return rows.isEmpty();}
 }
 private static boolean exactBackup(JSONObject row){return "uploaded".equals(row.optString("status"))&&!row.optBoolean("locationStripped")&&!row.optBoolean("persisted");}
 JSONObject verifyPhoneDelete(JSONObject body)throws Exception{
  JSONArray ids=body.getJSONArray("ids");if(ids.length()==0||ids.length()>100)throw new Exception("Select between 1 and 100 phone files per deletion batch.");
  boolean allowUnconfirmed=body.optBoolean("allowUnconfirmed",false);int verified=0,unconfirmed=0;
  for(int i=0;i<ids.length();i++){
   if(exactBackup(Gallery.known(ids.getString(i))))verified++;
   else{if(!allowUnconfirmed)throw new Exception("Some selected phone files are not confirmed in OneDrive. Review the deletion warning before continuing.");unconfirmed++;}
  }
  progress("Rechecking the selected phone files…",0,ids.length());
  for(int i=0;i<ids.length();i++){
   if(stopped)throw new Exception("Phone deletion verification stopped");JSONObject row=Gallery.known(ids.getString(i));progress("Checking phone file "+(i+1)+" of "+ids.length(),i,ids.length());
   if(exactBackup(row)){Gallery.unchanged(this,row);String algorithm=row.optString("hashType","quickxor");String hash=Gallery.hash(this,row,algorithm);Gallery.unchanged(this,row);Engine.call("verifyMatch",new JSONObject().put("size",row.getLong("size")).put("hash",hash).put("hashType",algorithm));}
   else Gallery.unchanged(this,row);
  }
  return PhoneDeletion.prepare(ids).put("verified",verified).put("unconfirmed",unconfirmed);
 }
 JSONObject upload(JSONObject body)throws Exception{
  JSONArray ids=body.getJSONArray("ids");if(ids.length()==0)throw new Exception("Select missing files first");String target=body.getString("destination");
  for(int i=0;i<ids.length();i++){JSONObject row=Gallery.known(ids.getString(i));if(row.optBoolean("persisted")||row.optBoolean("provisional")||!row.getString("status").equals("missing"))throw new Exception("Only freshly confirmed missing files can be uploaded");}
  progress("Refreshing OneDrive before uploading…",0,ids.length());Engine.call("scan",scanBody(new JSONObject().put("mode","all")));JSONArray outcomes=new JSONArray();
  for(int i=0;i<ids.length();i++){
   if(stopped)break;JSONObject row=Gallery.known(ids.getString(i));progress("Uploading "+(i+1)+" of "+ids.length()+": "+row.getString("name"),i,ids.length());
   try{
    Gallery.unchanged(this,row);String hash=row.optString("hash");
    try(ParcelFileDescriptor fd=Gallery.original(this,row)){
     if(fd==null)throw new Exception("Original unavailable");int nativeFd=ParcelFileDescriptor.dup(fd.getFileDescriptor()).detachFd();
     String album=body.optBoolean("preserveAlbums",false)?row.optString("album",""):"";JSONObject uploaded=Engine.call("upload",new JSONObject().put("fd",nativeFd).put("size",row.getLong("size")).put("hash",hash).put("name",row.getString("name")).put("conflictBehavior",body.optString("conflictBehavior","fail")).put("destination",target+(album.isEmpty()?"":"/"+album.replaceAll("/+$",""))));
     uploaded.remove("item");outcomes.put(uploaded.put("name",row.getString("name")).put("id",row.getString("id")));
    }
   }catch(Exception e){if(stopped)break;String reason=e.getMessage()==null?"Upload failed":e.getMessage();outcomes.put(new JSONObject().put("id",row.getString("id")).put("name",row.optString("name")).put("status","error").put("message",reason));}
  }
  boolean uploadStopped=stopped;Engine.call("resetCancel");JSONObject value=new JSONObject().put("outcomes",outcomes).put("requested",ids.length()).put("destination",target).put("preserveAlbums",body.optBoolean("preserveAlbums",false));
  if(uploadStopped)value.put("refreshError","Upload stopped before the comparison refresh");else try{value.put("comparison",compare(true));}catch(Exception e){value.put("refreshError",e.getMessage());}
  return value;
 }
 @Override public void onTimeout(int startId,int type){stopped=true;try{Engine.call("cancel");}catch(Exception ignored){}synchronized(lock){reserved=false;try{job.put("status","error").put("message","Android stopped the background task. Refresh before retrying.");}catch(Exception ignored){}}stopForeground(STOP_FOREGROUND_REMOVE);stopSelf();}
 @Override public IBinder onBind(Intent intent){return null;}
}
