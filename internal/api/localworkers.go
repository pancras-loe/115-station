package api

import("fmt";"os";"path/filepath";"runtime";"sync")

func localWorkerCount()int{n:=runtime.GOMAXPROCS(0)*4;if n<16{n=16};if n>64{n=64};return n}
// 仅供本地IO使用，不接入网盘请求或风控等待器。
func runLocalJobs(jobs []func()error)error{
 if len(jobs)==0{return nil};workers:=localWorkerCount();if workers>len(jobs){workers=len(jobs)}
 q:=make(chan func()error);var wg sync.WaitGroup;var mu sync.Mutex;var first error
 for i:=0;i<workers;i++{wg.Add(1);go func(){defer wg.Done();for job:=range q{if e:=job();e!=nil{mu.Lock();if first==nil{first=e};mu.Unlock()}}}()}
 for _,job:=range jobs{q<-job};close(q);wg.Wait();return first
}
// 按层并行读目录；不跟随符号链接，不允许扫描失败后继续清理。
func scanLocalTree(root string)([]string,error){
 dirs:=[]string{root};var files []string
 for len(dirs)>0{var next []string;var mu sync.Mutex;var jobs []func()error
  for _,dir:=range dirs{dir:=dir;jobs=append(jobs,func()error{entries,e:=os.ReadDir(dir);if e!=nil{return e};var sub,found []string;for _,entry:=range entries{p:=filepath.Join(dir,entry.Name());if entry.Type()&os.ModeSymlink!=0{return fmt.Errorf("本地范围含符号链接: %s",p)};if entry.IsDir(){sub=append(sub,p)}else{found=append(found,p)}};mu.Lock();next=append(next,sub...);files=append(files,found...);mu.Unlock();return nil})}
  if e:=runLocalJobs(jobs);e!=nil{return nil,e};dirs=next
 }
 return files,nil
}
