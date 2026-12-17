package api

import (
 "fmt"
 "os"
 "path/filepath"
 "reflect"
 "strings"
)

// inode+device identify renames without reading video content. Unsupported platforms
// retain ordinary add/remove detection instead of guessing from size and timestamps.
func localFileSignature(info os.FileInfo) string {
 base:=fmt.Sprintf("%d:%d",info.Size(),info.ModTime().UnixNano())
 v:=reflect.ValueOf(info.Sys());if v.IsValid()&&v.Kind()==reflect.Ptr&&!v.IsNil(){v=v.Elem()}
 if v.IsValid()&&v.Kind()==reflect.Struct {dev,ino:=v.FieldByName("Dev"),v.FieldByName("Ino");if dev.IsValid()&&ino.IsValid()&&dev.CanUint()&&ino.CanUint(){return fmt.Sprintf("inode:%d:%d|%s",dev.Uint(),ino.Uint(),base)}}
 return base
}
func localRenameIdentity(signature string)string{if strings.HasPrefix(signature,"inode:"){key,_,_:=strings.Cut(signature,"|");return key};return ""}

// A renamed directory already carries its sidecars. Only a changed media basename
// requires renaming adjacent per-file metadata. Generic movie/tvshow metadata stays.
func renameLocalSidecars(oldMedia,newMedia string)error{
 oldBase:=strings.TrimSuffix(filepath.Base(oldMedia),filepath.Ext(oldMedia));newBase:=strings.TrimSuffix(filepath.Base(newMedia),filepath.Ext(newMedia))
 if oldBase==newBase{return nil}
 dir:=filepath.Dir(newMedia)
 for _,suffix:=range []string{".nfo",".json",".mediainfo.json",filepath.Ext(oldMedia)+".json",filepath.Ext(oldMedia)+".nfo"}{
  from,to:=filepath.Join(dir,oldBase+suffix),filepath.Join(dir,newBase+suffix)
  st,e:=os.Lstat(from);if os.IsNotExist(e){continue};if e!=nil{return e};if !st.Mode().IsRegular(){return fmt.Errorf("伴随文件不是普通文件: %s",from)}
  if _,e=os.Lstat(to);e==nil{return fmt.Errorf("伴随文件目标已存在，保留原文件: %s",to)}else if !os.IsNotExist(e){return e}
  // Link is no-clobber: a concurrently created destination is never overwritten.
  if e=os.Link(from,to);e!=nil{return fmt.Errorf("伴随文件改名失败: %w",e)}
  if e=os.Remove(from);e!=nil{return fmt.Errorf("新伴随文件已建立，旧名称保留: %w",e)}
 }
 return nil
}
