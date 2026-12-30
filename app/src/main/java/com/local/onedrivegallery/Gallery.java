package com.local.onedrivegallery;

import android.Manifest;
import android.content.ContentUris;
import android.content.Context;
import android.content.pm.PackageManager;
import android.database.Cursor;
import android.database.sqlite.SQLiteDatabase;
import android.database.sqlite.SQLiteOpenHelper;
import android.net.Uri;
import android.os.Build;
import android.os.ParcelFileDescriptor;
import android.provider.MediaStore;
import org.json.JSONArray;
import org.json.JSONObject;
import java.util.HashMap;
import java.util.Map;

final class Gallery {
 static final Map<String,JSONObject> originals=new HashMap<>();
 private static SQLiteDatabase cache;
 private static synchronized SQLiteDatabase cache(Context c){
  if(cache==null)cache=new SQLiteOpenHelper(c.getApplicationContext(),"original-hashes.db",null,5){
   public void onCreate(SQLiteDatabase db){db.execSQL("CREATE TABLE hashes (uri TEXT PRIMARY KEY, size INTEGER, modified INTEGER, generation INTEGER, hash TEXT NOT NULL, sha1_hash TEXT, redacted_hash TEXT, redacted_size INTEGER)");db.execSQL("CREATE TABLE comparison_rows (uri TEXT PRIMARY KEY, size INTEGER NOT NULL, modified INTEGER NOT NULL, generation INTEGER NOT NULL, row TEXT NOT NULL, updated INTEGER NOT NULL)");}
   public void onUpgrade(SQLiteDatabase db,int oldVersion,int newVersion){if(oldVersion<2)db.execSQL("ALTER TABLE hashes ADD COLUMN sha1_hash TEXT");if(oldVersion<3)db.execSQL("ALTER TABLE hashes ADD COLUMN redacted_hash TEXT");if(oldVersion<4)db.execSQL("CREATE TABLE comparison_rows (uri TEXT PRIMARY KEY, size INTEGER NOT NULL, modified INTEGER NOT NULL, generation INTEGER NOT NULL, row TEXT NOT NULL, updated INTEGER NOT NULL)");if(oldVersion<5)db.execSQL("ALTER TABLE hashes ADD COLUMN redacted_size INTEGER");}
  }.getWritableDatabase();return cache;
 }
 static boolean full(Context c){return granted(c,Manifest.permission.READ_MEDIA_IMAGES)&&granted(c,Manifest.permission.READ_MEDIA_VIDEO);}
 static boolean granted(Context c,String permission){return c.checkSelfPermission(permission)==PackageManager.PERMISSION_GRANTED;}
 static JSONArray media(Context c)throws Exception {
  String mediaVersion=MediaStore.getVersion(c,MediaStore.VOLUME_EXTERNAL_PRIMARY);android.content.SharedPreferences prefs=c.getSharedPreferences("gallery-cache",Context.MODE_PRIVATE);if(!mediaVersion.equals(prefs.getString("mediaVersion",""))){cache(c).delete("hashes",null,null);cache(c).delete("comparison_rows",null,null);prefs.edit().putString("mediaVersion",mediaVersion).apply();}
  JSONArray rows=new JSONArray();synchronized(originals){originals.clear();}
  for(boolean video:new boolean[]{false,true}){
   Uri collection=video?MediaStore.Video.Media.getContentUri(MediaStore.VOLUME_EXTERNAL):MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL);
   String[] fields={"_id","_display_name","_size","relative_path","date_modified","width","height","duration","datetaken","generation_modified"};
   String[] imageFields={"_id","_display_name","_size","relative_path","date_modified","width","height","datetaken","generation_modified"};
   try(Cursor cursor=c.getContentResolver().query(collection,video?fields:imageFields,"is_pending=0 AND is_trashed=0",null,"date_modified DESC")){
    if(cursor==null)continue;
    while(cursor.moveToNext()){
     long size=cursor.getLong(2);if(size<=0)continue;
     Uri uri=ContentUris.withAppendedId(collection,cursor.getLong(0));
     JSONObject row=new JSONObject().put("id",uri.toString()).put("name",cursor.getString(1)).put("size",size).put("album",cursor.getString(3)).put("modified",cursor.getLong(4)).put("taken",cursor.getLong(video?8:7)).put("width",cursor.getInt(5)).put("height",cursor.getInt(6)).put("type",video?"video":"image").put("duration",video?cursor.getLong(7):0).put("source","On this phone").put("status","pending");
     row.put("generation",cursor.getLong(video?9:8));
     synchronized(originals){originals.put(uri.toString(),row);}rows.put(row);
    }
   }catch(SecurityException denied){/* The UI reports partial access, and only granted collections are enumerated. */}
  }
  return rows;
 }
 static JSONObject known(String id)throws Exception{synchronized(originals){JSONObject row=originals.get(id);if(row==null)throw new Exception("This phone file is no longer in the comparison. Compare again.");return row;}}
 static ParcelFileDescriptor original(Context c,JSONObject row)throws Exception{
  Uri uri=Uri.parse(row.getString("id"));
  if(!Gallery.granted(c,Manifest.permission.ACCESS_MEDIA_LOCATION)&&row.getString("type").equals("image"))throw new Exception("Allow access to original photo metadata to compare original bytes accurately");
  return c.getContentResolver().openFileDescriptor(MediaStore.setRequireOriginal(uri),"r");
 }
 static String hash(Context c,JSONObject row)throws Exception{return hash(c,row,"quickxor");}
 private static JSONObject hashFDInfo(ParcelFileDescriptor fd,String algorithm)throws Exception{
  if(fd==null)throw new Exception("The local original is unavailable");
  int nativeFd=ParcelFileDescriptor.dup(fd.getFileDescriptor()).detachFd();
  return Engine.call("hash",new JSONObject().put("fd",nativeFd).put("algorithm",algorithm));
 }
 private static String hashFD(ParcelFileDescriptor fd,String algorithm)throws Exception{return hashFDInfo(fd,algorithm).getString("hash");}
 static String hash(Context c,JSONObject row,String algorithm)throws Exception{
  try(ParcelFileDescriptor fd=original(c,row)){return hashFD(fd,algorithm);}
 }
 static ParcelFileDescriptor redacted(Context c,JSONObject row)throws Exception{
  Uri redacted=MediaStore.getRedactedUri(c.getContentResolver(),Uri.parse(row.getString("id")));
  if(redacted==null)throw new Exception("Android could not prepare a copy without location metadata");
  return c.getContentResolver().openFileDescriptor(redacted,"r");
 }
 static JSONObject redactedHash(Context c,JSONObject row)throws Exception{
  try(ParcelFileDescriptor fd=redacted(c,row)){
   JSONObject hashed=hashFDInfo(fd,"quickxor");long size=hashed.optLong("size",0);if(size<=0)size=fd.getStatSize();
   if(size<=0)throw new Exception("Android did not report the size of the copy without location metadata");
   return hashed.put("size",size);
  }
 }
 static String cachedHash(Context c,JSONObject row)throws Exception{
  unchanged(c,row);SQLiteDatabase db=cache(c);
  try(Cursor cur=db.query("hashes",new String[]{"hash"},"uri=? AND size=? AND modified=? AND generation=?",new String[]{row.getString("id"),String.valueOf(row.getLong("size")),String.valueOf(row.getLong("modified")),String.valueOf(row.getLong("generation"))},null,null,null)){
   if(cur.moveToFirst())return cur.getString(0);
  }
  String hash=hash(c,row);unchanged(c,row);android.content.ContentValues values=new android.content.ContentValues();values.put("uri",row.getString("id"));values.put("size",row.getLong("size"));values.put("modified",row.getLong("modified"));values.put("generation",row.getLong("generation"));values.put("hash",hash);db.insertWithOnConflict("hashes",null,values,SQLiteDatabase.CONFLICT_REPLACE);return hash;
 }
 static String cachedSHA1(Context c,JSONObject row)throws Exception{
  unchanged(c,row);SQLiteDatabase db=cache(c);String[] key={row.getString("id"),String.valueOf(row.getLong("size")),String.valueOf(row.getLong("modified")),String.valueOf(row.getLong("generation"))};
  try(Cursor cur=db.query("hashes",new String[]{"sha1_hash"},"uri=? AND size=? AND modified=? AND generation=?",key,null,null,null)){
   if(cur.moveToFirst()&&!cur.isNull(0))return cur.getString(0);
  }
  String sha1=hash(c,row,"sha1");unchanged(c,row);android.content.ContentValues values=new android.content.ContentValues();values.put("sha1_hash",sha1);
  if(db.update("hashes",values,"uri=? AND size=? AND modified=? AND generation=?",key)==0){
   String quick=row.optString("hash");if(quick.isEmpty())quick=cachedHash(c,row);
   values.put("uri",row.getString("id"));values.put("size",row.getLong("size"));values.put("modified",row.getLong("modified"));values.put("generation",row.getLong("generation"));values.put("hash",quick);db.insertWithOnConflict("hashes",null,values,SQLiteDatabase.CONFLICT_REPLACE);
  }
  return sha1;
 }
 static JSONObject cachedRedactedHash(Context c,JSONObject row)throws Exception{
  unchanged(c,row);SQLiteDatabase db=cache(c);String[] key={row.getString("id"),String.valueOf(row.getLong("size")),String.valueOf(row.getLong("modified")),String.valueOf(row.getLong("generation"))};
  try(Cursor cur=db.query("hashes",new String[]{"redacted_hash","redacted_size"},"uri=? AND size=? AND modified=? AND generation=?",key,null,null,null)){
   if(cur.moveToFirst()&&!cur.isNull(0)&&cur.getLong(1)>0)return new JSONObject().put("hash",cur.getString(0)).put("size",cur.getLong(1));
  }
  JSONObject redacted=redactedHash(c,row);unchanged(c,row);android.content.ContentValues values=new android.content.ContentValues();values.put("redacted_hash",redacted.getString("hash"));values.put("redacted_size",redacted.getLong("size"));
  if(db.update("hashes",values,"uri=? AND size=? AND modified=? AND generation=?",key)==0){
   String quick=row.optString("hash");if(quick.isEmpty())quick=cachedHash(c,row);
   values.put("uri",row.getString("id"));values.put("size",row.getLong("size"));values.put("modified",row.getLong("modified"));values.put("generation",row.getLong("generation"));values.put("hash",quick);db.insertWithOnConflict("hashes",null,values,SQLiteDatabase.CONFLICT_REPLACE);
  }
  return redacted;
 }
 static boolean hasSavedComparison(Context c)throws Exception{
  try(Cursor cur=cache(c).query("comparison_rows",new String[]{"uri"},null,null,null,null,null,"1")){return cur.moveToFirst();}
 }
 static void applySavedComparison(Context c,JSONArray rows)throws Exception{
  SQLiteDatabase db=cache(c);Map<String,JSONObject> savedRows=new HashMap<>();Map<String,Long> savedTimes=new HashMap<>();
  try(Cursor cur=db.query("comparison_rows",new String[]{"uri","size","modified","generation","row","updated"},null,null,null,null,null)){
   while(cur.moveToNext()){
    try{
     String key=cur.getString(0)+"\u001f"+cur.getLong(1)+"\u001f"+cur.getLong(2)+"\u001f"+cur.getLong(3);
     savedRows.put(key,new JSONObject(cur.getString(4)));savedTimes.put(key,cur.getLong(5));
    }catch(Exception ignored){}
   }
  }
  for(int i=0;i<rows.length();i++){
   JSONObject row=rows.getJSONObject(i);String key=row.getString("id")+"\u001f"+row.getLong("size")+"\u001f"+row.getLong("modified")+"\u001f"+row.getLong("generation");
   JSONObject saved=savedRows.get(key);if(saved==null)continue;
   for(String field:new String[]{"status","provisional","matches","possible","message","locationStripped"})if(saved.has(field))row.put(field,saved.get(field));
   row.put("persisted",true).put("statusAsOf",savedTimes.get(key));
  }
 }
 static void saveComparison(Context c,JSONArray rows,long updated,boolean fullAccess)throws Exception{
  SQLiteDatabase db=cache(c);db.beginTransaction();
  try{
   if(fullAccess)db.delete("comparison_rows",null,null);
   for(int i=0;i<rows.length();i++){
    JSONObject row=rows.getJSONObject(i),saved=new JSONObject(row.toString());
    for(String field:new String[]{"hash","sha1","hashError","redactedHashError","hashType","persisted","statusAsOf","version"})saved.remove(field);
    android.content.ContentValues values=new android.content.ContentValues();values.put("uri",row.getString("id"));values.put("size",row.getLong("size"));values.put("modified",row.getLong("modified"));values.put("generation",row.getLong("generation"));values.put("row",saved.toString());values.put("updated",updated);
    db.insertWithOnConflict("comparison_rows",null,values,SQLiteDatabase.CONFLICT_REPLACE);
   }
   db.setTransactionSuccessful();
  }finally{db.endTransaction();}
 }
 static void unchanged(Context c,JSONObject row)throws Exception {
  try(Cursor cursor=c.getContentResolver().query(Uri.parse(row.getString("id")),new String[]{"_size","date_modified","generation_modified"},null,null,null)){
   if(cursor==null||!cursor.moveToFirst()||cursor.getLong(0)!=row.getLong("size")||cursor.getLong(1)!=row.getLong("modified")||cursor.getLong(2)!=row.optLong("generation"))throw new Exception("A selected phone file changed. Compare again.");
  }
 }
}
