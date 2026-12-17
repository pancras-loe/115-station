package api

import (
 "fmt"
 "strings"
 "time"
 "unicode"
 "115-station/internal/model"
)

func logCell(s string)string{return strings.NewReplacer("\n"," ","\r"," ","|","／").Replace(s)}
func logPad(s string,width int)string{s=logCell(s);n:=0;for _,r:=range s{if unicode.Is(unicode.Han,r)||r>255{n+=2}else{n++}};if n<width{s+=strings.Repeat(" ",width-n)};return s}
func personTaskLogTable(job *model.TaskJob,elapsed time.Duration,out jobOutcome)string{
 rows:=[][2]string{{"任务",fmt.Sprintf("#%d %s",job.ID,job.Title)},{"状态","当前任务执行结束"},{"耗时",elapsed.String()}}
 if r,ok:=out.Result.(personJobResult);ok{
 rows=append(rows,[][2]string{{"检查片目",fmt.Sprintf("%d 部",r.Titles)},{"处理人物",fmt.Sprintf("%d 人",r.Handled)},{"补全头像",fmt.Sprintf("%d 人",r.Images)},{"中文姓名",fmt.Sprintf("%d 人",r.Renamed)},{"中文简介",fmt.Sprintf("%d 人",r.Bios)},{"本地NFO改写",fmt.Sprintf("%d 个",r.NFOs)},{"本地头像保存",fmt.Sprintf("%d 张",r.ActorImages)}}...)
        for _,detail:=range r.EmbyChanges{rows=append(rows,[2]string{"Emby演员表写回",detail})}
 for _,state:=range []string{personStateFailed,personStateNoMatch,personStateNoImage,personStateNoZh,personStateNameTaken,personStateNoBio}{if n:=r.States[state];n>0{rows=append(rows,[2]string{personStateText[state],fmt.Sprintf("%d 人",n)})}}
 if r.Merged+r.Relinked>0{rows=append(rows,[2]string{"重复人物处理",fmt.Sprintf("合并 %d 人，关联更新 %d 部",r.Merged,r.Relinked)})}
 }
 // 保留执行器的范围、续扫、上限与错误说明，避免只看数字误以为全部补全。
 for _,note:=range strings.Split(out.Message,"；"){if strings.TrimSpace(note)!=""{rows=append(rows,[2]string{"执行说明",strings.TrimSpace(note)})}}
 lines:=[]string{"[队列] 演职人员补全结果","  | 项目                     | 结果","  |--------------------------|------------------------------"}
 for _,row:=range rows{lines=append(lines,"  | "+logPad(row[0],24)+" | "+logCell(row[1]))}
 return strings.Join(lines,"\n")
}
