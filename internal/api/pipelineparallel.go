package api

import (
 "context"
 "fmt"
 "hash/fnv"
 "path/filepath"
 "strings"
 "sync"
 "time"
)

func copyPipelineMap[K comparable,V any](in map[K]V)map[K]V{out:=make(map[K]V,len(in));for k,v:=range in{out[k]=v};return out}

var tmdbRequestPace struct{sync.Mutex;last time.Time}
func paceTmdbRequest(){tmdbRequestPace.Lock();defer tmdbRequestPace.Unlock();if d:=100*time.Millisecond-time.Since(tmdbRequestPace.last);d>0{time.Sleep(d)};tmdbRequestPace.last=time.Now()}

var mediaFileLocks [1024]sync.Mutex
func lockMediaFile(p string)func(){h:=fnv.New32a();_,_=h.Write([]byte(filepath.Clean(p)));m:=&mediaFileLocks[h.Sum32()%uint32(len(mediaFileLocks))];m.Lock();return m.Unlock}
var mediaPathLocks [256]sync.Mutex
func lockMediaPath(p string)func(){h:=fnv.New32a();_,_=h.Write([]byte(strings.ToLower(filepath.Clean(p))));m:=&mediaPathLocks[h.Sum32()%uint32(len(mediaPathLocks))];m.Lock();return m.Unlock}

// 固定worker池；取消后不启动新条目，已启动条目完成后才返回。
func runPipelineBatch(ctx context.Context,n,workers int,fn func(int)error)error{
 if n==0{return nil};if workers<1{workers=1};if workers>n{workers=n}
 q:=make(chan int);var wg sync.WaitGroup;var mu sync.Mutex;var first error
 for w:=0;w<workers;w++{wg.Add(1);go func(){defer wg.Done();for i:=range q{if ctx.Err()!=nil{continue};e:=func()(err error){defer func(){if r:=recover();r!=nil{err=fmt.Errorf("并发条目异常: %v",r)}}();return fn(i)}();if e!=nil{mu.Lock();if first==nil{first=e};mu.Unlock()}}}()}
 for i:=0;i<n;i++{select{case <-ctx.Done():close(q);wg.Wait();return ctx.Err();case q<-i:}}
 close(q);wg.Wait();if first!=nil{return first};return ctx.Err()
}
