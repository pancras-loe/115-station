<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Plus, Pencil, Trash2, GripVertical } from '@lucide/vue'
import { libraryApi } from '@/api'
import { http } from '@/api/client'
import type { SchemeView, MediaLib } from '@/api/library'
import DirPickerModal from '@/components/DirPickerModal.vue'
import HButton from '@/components/hero/HButton.vue'
import HInput from '@/components/hero/HInput.vue'
import HModal from '@/components/hero/HModal.vue'
import HSelect from '@/components/hero/HSelect.vue'
import HSwitch from '@/components/hero/HSwitch.vue'
import HSegmented from '@/components/hero/HSegmented.vue'
import HNumberInput from '@/components/hero/HNumberInput.vue'
import HMultiSelect from '@/components/hero/HMultiSelect.vue'
import FieldRow from '@/components/ui/FieldRow.vue'
import SectionCard from '@/components/ui/SectionCard.vue'
import { toastError, useFeedback } from '@/composables/useFeedback'
import { GENRE_CHIPS, LANG_CHIPS, REGION_CHIPS } from './catSimple'

type Rule = { id:string; name:string; dir_name:string; enabled:boolean; media_type:string; match_mode:string; watching_status:string; actors:string[]; genres:string[]; genre_match:string; exclude_genres:string[]; countries:string[]; languages:string[]; studios:string[]; keywords:string[]; ratings:string[]; file_extensions:string[]; year_min:number; year_max:number; runtime_min:number; runtime_max:number; min_rating:number; legacy?:Record<string,unknown>; actor_ids?:string[]; actor_options?:Option[]; target_cid?:string; target_account?:number }
type Policy = { rules:Rule[]; revision:number }
const { message, dialog } = useFeedback()
const schemes = ref<SchemeView[]>([])
const libraries = ref<MediaLib[]>([])
const folderShow = ref(false)
const folderAccount=ref(0)
const accountOptions=ref<{label:string;value:number}[]>([{label:'主账号',value:0}])
const boundLib=computed(()=>libraries.value.find(l=>l.scheme_id===current.value))
const newLib=ref<number|null>(null)
function chooseFolder(){if(!boundLib.value){message.error('此旧方案尚未绑定媒体库，请新建绑定方案');return}folderAccount.value=boundLib.value.account;folderShow.value=true}
function pickedFolder(p:{cid:string;path:string}){const lib=boundLib.value;const root=lib?.path.replace(/\/$/,'');if(!lib||!root||(p.path!==root&&!p.path.startsWith(root+'/'))){message.error('请选择绑定媒体库内的目录');return}draft.value.target_cid=p.cid;draft.value.target_account=lib.account;draft.value.dir_name=p.path;folderShow.value=false}
async function removeScheme(id:number){const s=schemes.value.find(s=>s.id===id);if(!s)return;if(!await dialog.confirm({title:`移除策略方案「${s.name}」`,content:'方案及分类规则将移除，媒体库文件保持原位。需要更换绑定时请重新创建方案。',actions:[{label:'取消',value:false,variant:'tertiary'},{label:'移除',value:true,variant:'danger'}]}))return;try{await http.del(`/organize/sorting-bound/${id}`);if(current.value===id)current.value=0;await reload()}catch(e){toastError(e,'移除失败')}}
const current = ref<number>(0)
const policy = ref<Policy>({ rules:[],revision:0 })
const busy = ref(false)
const editor = ref(false)
const filter = ref('all')
const name = ref('')
const nameShow = ref(false)
const source = ref('')
const conversionNote = ref('')
const draft = ref<Rule>(empty())
const filters = [{label:'全部',value:'all'},{label:'电影',value:'movie'},{label:'剧集',value:'tv'},{label:'混合',value:'mixed'}]
const mediaOptions = [{label:'混合',value:'all'},{label:'仅电影',value:'movie'},{label:'仅剧集',value:'tv'}]
const shown = computed(() => policy.value.rules.filter(r => filter.value === 'all' || r.media_type === (filter.value === 'mixed' ? 'all' : filter.value)))
// 局域网 HTTP 不提供 randomUUID；规则 ID 仅用于列表身份，兼容非安全上下文。
function newRuleId(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') return globalThis.crypto.randomUUID()
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') globalThis.crypto.getRandomValues(bytes)
  else for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  return 'rule-' + Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
}
function empty():Rule { return {id:newRuleId(),name:'',dir_name:'',enabled:true,media_type:'all',match_mode:'and',watching_status:'all',actors:[],genres:[],genre_match:'any',exclude_genres:[],countries:[],languages:[],studios:[],keywords:[],ratings:[],file_extensions:[],year_min:0,year_max:0,runtime_min:0,runtime_max:0,min_rating:0} }
async function reload() {
 busy.value=true
 try { const libs=await libraryApi.getMediaLibs();accountOptions.value=[{label:'主账号',value:0},...libs.accounts.filter(a=>!a.main).map(a=>({label:a.name,value:a.id}))];schemes.value=libs.schemes;libraries.value=libs.libs;if(!current.value)current.value=schemes.value[0]?.id??0;await loadPolicy() }
 catch(e){toastError(e,'读取整理策略失败')}finally{busy.value=false}
}
async function loadPolicy(){if(current.value)policy.value=await http.get<Policy>(`/organize/sorting-policies/${current.value}`)}
async function pick(id:number){if(busy.value)return;current.value=id;try{await loadPolicy()}catch(e){toastError(e,'读取策略失败')}}
async function persist(rules:Rule[]) {
 if(busy.value)return false
 busy.value=true
 try{policy.value=await http.put<Policy>(`/organize/sorting-policies/${current.value}`,{rules,revision:policy.value.revision});return true}
 catch(e){toastError(e,'保存失败');return false}finally{busy.value=false}
}
function edit(rule?:Rule){source.value=rule?.id??'';draft.value=rule?{...empty(),...JSON.parse(JSON.stringify(rule))}:empty();for(const f of fields){draft.value[f.key]??=[]}convertLegacy();folderAccount.value=draft.value.target_account??0;choices.value.actors=[...(draft.value.actor_options??[])];editor.value=true;for(const kind of ['countries','languages','movie_genres','tv_genres'])if(!choices.value[kind])void fetchOptions(kind)}
async function saveDraft(){
 for(const key of ['year_min','year_max','runtime_min','runtime_max','min_rating'] as const)draft.value[key]=Number(draft.value[key])||0
 if(!draft.value.name.trim()||!draft.value.dir_name.trim()){message.error('请填写规则名称和目标目录');return}
 const rules=policy.value.rules.map(r=>r.id===source.value?draft.value:r)
 if(!source.value)rules.push(draft.value)
 if(await persist(rules)){editor.value=false;message.success('规则已保存')}
}
async function toggle(rule:Rule){await persist(policy.value.rules.map(r=>r.id===rule.id?{...r,enabled:!r.enabled}:r))}
async function remove(rule:Rule){
 if(!await dialog.confirm({title:`删除规则「${rule.name}」`,content:'删除后新整理内容不再命中此规则，现有文件保持原位置。',actions:[{label:'取消',value:false,variant:'tertiary'},{label:'删除',value:true,variant:'danger'}]}))return
 await persist(policy.value.rules.filter(r=>r.id!==rule.id))
}
const dragging=ref('')
const ruleList=ref<HTMLElement>()
let dragFrame=0
let dragState: null | { id:string; pointer:number; startY:number; y:number; offset:number; originTop:number; index:number; order:Rule[]; heights:Map<string,number>; nodes:Map<string,HTMLElement>; springs:Map<string,{y:number;v:number}>; last:number; height:number; scrollY:number }=null
function startDrag(event:PointerEvent,id:string){
 if(filter.value!=='all'||busy.value||dragState||event.button!==0)return
 const list=ruleList.value;if(!list)return
 const nodes=new Map<string,HTMLElement>();const heights=new Map<string,number>();const springs=new Map<string,{y:number;v:number}>()
 const bounds=list.getBoundingClientRect();let top=0
 list.querySelectorAll<HTMLElement>('.rule').forEach(node=>{const key=node.dataset.ruleId!;nodes.set(key,node);heights.set(key,node.getBoundingClientRect().height);springs.set(key,{y:top,v:0});top+=node.getBoundingClientRect().height})
 const node=nodes.get(id);if(!node)return
 event.preventDefault();const rect=node.getBoundingClientRect()
 dragState={id,pointer:event.pointerId,startY:event.clientY,y:event.clientY,offset:event.clientY-rect.top,originTop:bounds.top,index:policy.value.rules.findIndex(r=>r.id===id),order:[...policy.value.rules],heights,nodes,springs,last:performance.now(),height:rect.height,scrollY:window.scrollY}
 dragging.value=id;list.style.height=`${top}px`;list.classList.add('sorting-active')
 for(const [key,el]of nodes){el.style.position='absolute';el.style.top='0';el.style.left='0';el.style.width='100%';el.style.zIndex=key===id?'3':'1';el.style.transform=`translateY(${springs.get(key)!.y}px)`}
 document.body.style.userSelect='none';document.body.style.cursor='grabbing'
 window.addEventListener('pointermove',dragPointerMove);window.addEventListener('pointerup',finishDrag);window.addEventListener('pointercancel',cancelDrag);window.addEventListener('keydown',dragKey)
 dragFrame=requestAnimationFrame(animateDrag)
}
function dragPointerMove(event:PointerEvent){if(dragState&&event.pointerId===dragState.pointer)dragState.y=event.clientY}
function animateDrag(now:number){
 const d=dragState;if(!d)return
 const dt=Math.min((now-d.last)/1000,.032);d.last=now
 const edge=64;const vh=window.innerHeight
 if(d.y<edge)window.scrollBy(0,-Math.min(14,(edge-d.y)*.2));else if(d.y>vh-edge)window.scrollBy(0,Math.min(14,(d.y-vh+edge)*.2))
 const floatingTop=d.y-d.offset-d.originTop+window.scrollY-d.scrollY
 const rest=d.order.filter(r=>r.id!==d.id);let index=0;let cursor=0
 // 每帧按剩余行的布局中心重算目标索引，动画位置不参与判定以避免抖动。
 for(const r of rest){const h=d.heights.get(r.id)!;if(floatingTop+d.height/2>cursor+h/2){index++;cursor+=h}else break}
 d.index=index
 const arranged=[...rest];arranged.splice(index,0,d.order.find(r=>r.id===d.id)!)
 let target=0
 for(const r of arranged){const node=d.nodes.get(r.id)!;if(r.id===d.id){node.style.transform=`translateY(${floatingTop}px)`}else{const spring=d.springs.get(r.id)!;const steps=Math.max(1,Math.ceil(dt/.008));for(let i=0;i<steps;i++){const step=dt/steps;spring.v+=((target-spring.y)*420-spring.v*34)*step;spring.y+=spring.v*step}node.style.transform=`translateY(${spring.y}px)`}target+=d.heights.get(r.id)!}
 dragFrame=requestAnimationFrame(animateDrag)
}
function cleanupDrag(){
 cancelAnimationFrame(dragFrame)
 if(dragState)for(const node of dragState.nodes.values()){for(const key of ['position','top','left','width','z-index','transform'])node.style.removeProperty(key)}
 ruleList.value?.style.removeProperty('height');ruleList.value?.classList.remove('sorting-active');document.body.style.removeProperty('user-select');document.body.style.removeProperty('cursor')
 window.removeEventListener('pointermove',dragPointerMove);window.removeEventListener('pointerup',finishDrag);window.removeEventListener('pointercancel',cancelDrag);window.removeEventListener('keydown',dragKey)
 dragging.value='';dragState=null
}
async function finishDrag(event:PointerEvent){const d=dragState;if(!d||event.pointerId!==d.pointer)return;const rules=d.order.filter(r=>r.id!==d.id);rules.splice(d.index,0,d.order.find(r=>r.id===d.id)!);const changed=rules.some((r,i)=>r.id!==d.order[i].id);cleanupDrag();if(changed){policy.value.rules=rules;if(!await persist(rules))policy.value.rules=d.order}}
function cancelDrag(){cleanupDrag()}
function dragKey(event:KeyboardEvent){if(event.key==='Escape'){event.preventDefault();cancelDrag()}}
onBeforeUnmount(cleanupDrag)
async function move(rule:Rule,delta:number){const a=[...policy.value.rules],i=a.findIndex(r=>r.id===rule.id),j=i+delta;if(j<0||j>=a.length)return;[a[i],a[j]]=[a[j],a[i]];await persist(a)}
const genreLabels:Record<string,string>={'28':'动作','12':'冒险','16':'动画','35':'喜剧','80':'犯罪','99':'纪录','18':'剧情','10751':'家庭','14':'奇幻','36':'历史','27':'恐怖','10402':'音乐','9648':'悬疑','10749':'爱情','878':'科幻','10770':'电视电影','53':'惊悚','10752':'战争','37':'西部','10759':'动作与冒险','10762':'儿童','10763':'新闻','10764':'真人秀','10765':'科幻与奇幻','10766':'肥皂剧','10767':'脱口秀','10768':'战争与政治'}
function conditionLabel(key:string,value:string,_media:string):string {
 const prefix=value.match(/^[+!\-?]/)?.[0]??'';const code=value.slice(prefix.length)
 let label=code
 if((key==='genres'||key==='exclude_genres'))label=genreLabels[code]??[...(choices.value.movie_genres??[]),...(choices.value.tv_genres??[])].find(o=>o.value===code)?.label??`未知类型（${code}）`
 if(key==='countries')label=choices.value.countries?.find(o=>o.value===code)?.label??REGION_CHIPS.find(c=>c.codes.includes(code))?.label??code
 if(key==='languages')label=chineseLanguage({value:code,label:code}).label
 return (prefix==='!'||prefix==='-'?'排除 ':prefix==='+'?'必须 ':'')+label
}
function summary(r:Rule){
 const bits:string[]=[]
 const add=(label:string,key:string,values:string[])=>{if(values.length)bits.push(`${label}：${values.map(v=>conditionLabel(key,v,r.media_type)).join('、')}`)}
 if(r.legacy){
  const labels:Record<string,[string,string]>={genre_ids:['类型 / 风格','genres'],origin_country:['国家 / 地区','countries'],production_countries:['制片地区','countries'],original_language:['原始语言','languages'],release_year:['年份','year'],keywords:['片名关键词','keywords'],include_keywords:['TMDB 关键词','keywords'],series_keywords:['片名系列','keywords'],series_actors:['演员系列','actors'],series_directors:['导演系列','actors'],custom_regex:['正则','regex'],ext:['扩展名','file_extensions']}
  for(const [key,[label,field]]of Object.entries(labels)){const text=String(r.legacy[key]??'').trim();if(text)add(label,field,field==='regex'?[text]:text.split(/[,，;；\n]+/).map(v=>v.trim()).filter(Boolean))}
 }else{
  if(r.actor_ids?.length)bits.push(`演员：${r.actor_options?.map(o=>o.label).join('、')||r.actor_ids.join('、')}`)
  for(const f of fields)add(f.key==='genres'?`包含类型（${r.genre_match==='all'?'全部':'任一'}）`:f.label,f.key,r[f.key]??[])
  if(r.year_min||r.year_max)bits.push(`年份：${r.year_min||'不限'}–${r.year_max||'不限'}`)
  if(r.runtime_min||r.runtime_max)bits.push(`时长：${r.runtime_min||0}–${r.runtime_max||'不限'} 分钟`)
  if(r.min_rating)bits.push(`评分 ≥ ${r.min_rating}`)
 }
 if(r.watching_status==='watching')bits.push('追剧中')
 return bits.length?`${r.match_mode==='or'?'满足任一':'满足所有'} · ${bits.join(' · ')}`:'无附加条件，匹配此媒体类型的所有内容'
}
function summaryTags(r:Rule){
 const colors=['logic','actors','genres','countries','languages','studios','keywords','ratings','extensions','year','runtime','score']
 const tone=(text:string)=>{
  if(text.startsWith('排除类型'))return 'exclude'
  if(text.startsWith('满足'))return 'logic'
  const labels=[['演员','actors'],['类型','genres'],['国家','countries'],['地区','countries'],['语言','languages'],['工作室','studios'],['关键词','keywords'],['分级','ratings'],['扩展名','extensions'],['年份','year'],['时长','runtime'],['评分','score']]
  return labels.find(([label])=>text.includes(label!))?.[1]??'logic'
 }
 return summary(r).split(' · ').map((text,i)=>({text,tone:tone(text)||colors[i%colors.length]}))
}
type ListKey='actors'|'genres'|'exclude_genres'|'countries'|'languages'|'studios'|'keywords'|'ratings'|'file_extensions'
const fields:{key:ListKey;label:string;hint:string}[]=[{key:'actors',label:'包含演员',hint:'演员姓名，回车添加；包含任一姓名即满足本项'},{key:'genres',label:'包含类型',hint:'按类型匹配方式选择任一命中或全部命中'},{key:'exclude_genres',label:'排除类型',hint:'命中任意排除类型即不匹配，优先于 AND / OR'},{key:'countries',label:'国家 / 地区',hint:'国家或地区代码，如 CN、US'},{key:'languages',label:'原始语言',hint:'语言代码，如 zh、en、ja'},{key:'studios',label:'工作室',hint:'制作公司名称，回车添加'},{key:'keywords',label:'关键词',hint:'片名、别名或 TMDB 标签关键词'},{key:'ratings',label:'分级',hint:'如 PG-13、R、TV-MA'},{key:'file_extensions',label:'文件扩展名',hint:'如 mkv、mp4、iso，不含点'}]
const genreOptions=computed(()=>{const list=draft.value.media_type==='movie'?GENRE_CHIPS.movie:draft.value.media_type==='tv'?GENRE_CHIPS.tv:[...GENRE_CHIPS.movie,...GENRE_CHIPS.tv];return list})
function chips(key:ListKey){const list=(key==='genres'||key==='exclude_genres')?genreOptions.value:key==='countries'?REGION_CHIPS:key==='languages'?LANG_CHIPS:[];return list.flatMap(c=>c.codes.map(value=>({label:c.label,value}))).filter((c,i,a)=>a.findIndex(x=>x.value===c.value)===i)}
type Option = { label:string; value:string; image?:string; hint?:string }
const languageNames = typeof Intl.DisplayNames === 'function' ? new Intl.DisplayNames(['zh-Hans'], {type:'language',fallback:'none'}) : null
const movieLanguageOrder = ['zh','cmn','en','cn','yue','ja','ko','fr','es','de','it','hi','pt','ru','th','vi','id','ta','te','tr','ar','fa','sv','da','no','nl','pl','fi','he','ms','tl']
function sortMovieLanguages(options:Option[]):Option[] {
 return [...options].sort((a,b)=>{
  const ai=movieLanguageOrder.indexOf(a.value),bi=movieLanguageOrder.indexOf(b.value)
  const rank=(ai<0?movieLanguageOrder.length:ai)-(bi<0?movieLanguageOrder.length:bi)
  return rank||a.label.localeCompare(b.label,'zh-CN')||a.value.localeCompare(b.value)
 })
}
function chineseLanguage(option:Option):Option {
 const aliases:Record<string,string>={zh:'国语',cmn:'国语',cn:'粤语',yue:'粤语',en:'英语',ja:'日语',ko:'韩语',fr:'法语',de:'德语',es:'西班牙语',pt:'葡萄牙语',ru:'俄语',it:'意大利语',hi:'印地语',th:'泰语',vi:'越南语',und:'未确定语言',xx:'无对白',zxx:'无语言内容'}
 let label=aliases[option.value]
 if(!label){try{label=languageNames?.of(option.value)??''}catch{label=''}}
 if(!label||!/[\u3400-\u9fff]/.test(label))label=`其他语言（${option.value}）`
 return {...option,label}
}
const choices = ref<Record<string,Option[]>>({})
const searching = ref<Record<string,boolean>>({})
const timers:Record<string,ReturnType<typeof setTimeout>> = {}
const sequences:Record<string,number> = {}
const actorModel=computed({get:()=>draft.value.actor_ids??[],set:(v:string[])=>{draft.value.actor_ids=v;draft.value.actor_options=(choices.value.actors??[]).filter(o=>v.includes(o.value))}})
async function fetchOptions(kind:string,q=''){
 const sequence=(sequences[kind]??0)+1;sequences[kind]=sequence;searching.value[kind]=true
 try{const out=await http.get<{data:Option[]}>(`/organize/sorting-options?kind=${kind}&q=${encodeURIComponent(q)}`);if(sequences[kind]!==sequence)return;const saved=kind==='actors'?draft.value.actor_options??[]:[];const rows=kind==='languages'?out.data.map(chineseLanguage):kind.endsWith('_genres')?out.data.map(o=>({...o,label:o.value==='10765'?'科幻与奇幻':o.value==='10768'?'战争与政治':o.label})):out.data;choices.value[kind]=[...saved,...rows].filter((o,i,a)=>a.findIndex(x=>x.value===o.value)===i)}
 catch(e){if(sequences[kind]===sequence)toastError(e,'读取条件选项失败')}finally{if(sequences[kind]===sequence)searching.value[kind]=false}
}
function searchOptions(key:string,q:string){clearTimeout(timers[key]);sequences[key]=(sequences[key]??0)+1;timers[key]=setTimeout(()=>{void fetchOptions(key,q)},300)}
function optionsFor(key:ListKey):Option[]{
 if(key==='actors')return choices.value.actors??[]
 if(key==='studios')return choices.value.studios??[]
 if(key==='keywords')return choices.value.keywords??[]
 if(key==='ratings')return ['G','PG','PG-13','R','NC-17','TV-Y','TV-Y7','TV-G','TV-PG','TV-14','TV-MA'].map(value=>({label:value,value}))
 if(key==='file_extensions')return ['iso','mkv','mp4','m2ts','ts','avi','mov','wmv','rmvb','flv','mpg','mpeg'].map(value=>({label:value,value}))
 if(key==='languages')return sortMovieLanguages((choices.value.languages?.length?choices.value.languages:chips(key)).map(chineseLanguage))
 if(key==='countries'){const order=['CN','HK','TW','US','JP','KR','GB','FR','DE','IT','ES','IN','TH','CA','AU','RU','SG','MY','MO'];return [...(choices.value[key]?.length?choices.value[key]:chips(key))].map(o=>({...o,label:o.value==='CN'?'中国大陆':o.label})).sort((a,b)=>{const ai=order.indexOf(a.value),bi=order.indexOf(b.value);return (ai<0?999:ai)-(bi<0?999:bi)||a.label.localeCompare(b.label,'zh-CN')})}
 if((key==='genres'||key==='exclude_genres')){const rows=draft.value.media_type==='movie'?choices.value.movie_genres:draft.value.media_type==='tv'?choices.value.tv_genres:[...(choices.value.movie_genres??[]),...(choices.value.tv_genres??[])];return rows?.length?rows.filter((o,i,a)=>a.findIndex(x=>x.value===o.value)===i):chips(key)}
 return []
}
onBeforeUnmount(()=>Object.values(timers).forEach(clearTimeout))
async function createScheme(){if(!newLib.value){message.error('请选择媒体库');return}try{const out=await http.post<{id:number}>('/organize/sorting-bound',{name:name.value,lib_id:newLib.value});current.value=out.id;nameShow.value=false;await reload()}catch(e){toastError(e,'创建失败')}}
function convertLegacy(){
 conversionNote.value=''
 const old=draft.value.legacy;if(!old)return
 const get=(key:string)=>String(old[key]??'').split(/[,，;；\n]+/).map(s=>s.trim()).filter(Boolean)
 draft.value.genres=get('genre_ids');draft.value.countries=[...get('origin_country'),...get('production_countries')];draft.value.languages=get('original_language');draft.value.keywords=[...get('keywords'),...get('include_keywords')];draft.value.actors=get('series_actors');draft.value.file_extensions=get('ext')
 const year=String(old.release_year??'').trim().match(/^(\d{4})(?:\s*-\s*(\d{4}))?$/)
 if(year){draft.value.year_min=Number(year[1]);draft.value.year_max=Number(year[2]??year[1])}
 const special=['custom_regex','series_keywords','series_directors'].some(k=>String(old[k]??'').trim())||Object.values(old).some(v=>typeof v==='string'&&/(?:^|[,，;；])\s*[+!\-]/.test(v))||(!year&&String(old.release_year??'').trim())
 if(special)conversionNote.value='原规则含正则、系列或特殊条件，请核对新表单后保存；取消将保留原规则。'
 delete draft.value.legacy
}
onMounted(reload)
</script>

<template>
 <SectionCard title="整理策略" hint="策略方案绑定媒体库，按优先级匹配该库转存目录内的待整理内容">
  <div class="actions"><HSelect :model-value="current" :options="schemes.map(s=>({label:s.name,value:s.id}))" @update:model-value="v=>v&&pick(Number(v))"><template #option-action="{option}"><button type="button" class="scheme-remove" :aria-label="`移除 ${option.label}`" @pointerdown.stop.prevent @pointerup.stop.prevent @click.stop.prevent="removeScheme(Number(option.value))">移除</button></template></HSelect><HButton @click="name='';nameShow=true"><Plus :size="14"/>新建策略方案</HButton><HButton variant="primary" :disabled="!current || busy" @click="edit()"><Plus :size="15"/>添加新规则</HButton></div>
  <p class="note">绑定媒体库：{{ boundLib?`${boundLib.name}（${boundLib.account_name||'主账号'}）`:'旧方案未绑定，请移除后重新创建' }}。方案名称及绑定创建后不可修改。</p>
  <div class="stats"><span>{{ policy.rules.length }} 条规则</span><span>{{ policy.rules.filter(r=>r.enabled).length }} 条已启用</span></div>
  <p class="note">规则目标目录限于绑定媒体库及所属账号，已入库内容跳过。更换媒体库需移除方案后重新创建，避免目录路径错配。</p>
  <div class="manager-toolbar"><HSegmented v-model="filter" :options="filters"/><span class="note">全部模式可拖拽调整优先级</span></div>
  <div ref="ruleList" class="rules">
   <div v-for="r in shown" :key="r.id" :data-rule-id="r.id" class="rule" :class="{disabled:!r.enabled, 'rule-dragging':dragging===r.id}">
    <button v-if="filter==='all'" type="button" class="drag-handle" :disabled="busy" :aria-label="`拖动排序 ${r.name}`" @pointerdown="startDrag($event,r.id)"><GripVertical :size="18"/></button>
    <div class="rule-main"><div class="rule-title">{{ r.name }}<span class="badge" :class="`media-${r.media_type}`">{{ r.media_type==='movie'?'电影':r.media_type==='tv'?'剧集':'混合' }}</span><span v-if="!r.enabled" class="badge">已禁用</span><span v-if="r.watching_status==='watching'" class="badge">追剧中</span></div><div class="note rule-directory"><span class="directory-label">目录：</span><span class="directory-path">{{ r.dir_name }}</span></div><div class="note summary"><span v-for="(tag,i) in summaryTags(r)" :key="i" class="condition-tag" :class="`tag-${tag.tone}`">{{ tag.text }}</span></div></div>
    <div class="row-actions"><HSwitch :model-value="r.enabled" :disabled="busy" :aria-label="`启用 ${r.name}`" @update:model-value="toggle(r)"/><HButton v-if="filter==='all'" variant="ghost" size="sm" title="上移" @click="move(r,-1)">↑</HButton><HButton v-if="filter==='all'" variant="ghost" size="sm" title="下移" @click="move(r,1)">↓</HButton><HButton variant="ghost" size="sm" :disabled="busy" title="编辑" @click="edit(r)"><Pencil :size="15"/></HButton><HButton variant="ghost" size="sm" :disabled="busy" title="删除" @click="remove(r)"><Trash2 :size="15"/></HButton></div>
   </div><p v-if="!shown.length" class="empty">暂无规则</p>
  </div>
 </SectionCard>
 <HModal v-model:show="editor" :title="source?'编辑整理规则':'添加整理规则'" width="650px" persistent>
  <div class="rule-form">
  <FieldRow label="规则名称"><HInput v-model="draft.name" placeholder="例如：动画电影"/></FieldRow>
  <FieldRow label="目录账号"><HSelect v-model="folderAccount" :options="accountOptions" disabled/></FieldRow>
  <FieldRow label="目标目录" hint="选择绑定媒体库下的目标目录，账号随媒体库固定"><div class="directory-picker"><HInput :model-value="draft.dir_name" readonly placeholder="请选择目标目录"/><HButton @click="chooseFolder">选择目录</HButton></div></FieldRow>
  <FieldRow label="媒体类型"><HSegmented v-model="draft.media_type" :options="mediaOptions"/></FieldRow>
   <div class="conditions-heading">匹配条件</div>
   <p v-if="conversionNote" class="note" role="status">{{ conversionNote }}</p>
   <FieldRow label="匹配逻辑" hint="AND：必须同时满足所有已设置条件。OR：满足任一已设置条件即可命中。"><HSegmented v-model="draft.match_mode" :options="[{label:'满足所有 (AND)',value:'and'},{label:'满足任一 (OR)',value:'or'}]"/></FieldRow>
   <FieldRow v-if="draft.media_type==='tv'" label="追剧状态"><HSegmented v-model="draft.watching_status" :options="[{label:'常规分类',value:'all'},{label:'追剧中',value:'watching'}]"/></FieldRow>
   <FieldRow label="包含类型匹配" hint="任一：包含其中一种即可；全部：必须同时包含所选类型。排除类型始终优先生效。"><HSegmented v-model="draft.genre_match" :options="[{label:'任一命中',value:'any'},{label:'全部命中',value:'all'}]"/></FieldRow>
   <FieldRow v-for="f in fields" :key="f.key" :label="f.label">
    <HMultiSelect v-if="f.key==='actors'" v-model="actorModel" :options="optionsFor('actors')" remote :loading="searching.actors" placeholder="输入以搜索并添加演员" @search="q=>searchOptions('actors',q)"/>
    <HMultiSelect v-else v-model="draft[f.key]" :options="optionsFor(f.key)" :remote="f.key==='studios'||f.key==='keywords'" :loading="searching[f.key]" :creatable="f.key==='keywords'||f.key==='file_extensions'" :placeholder="f.key==='studios'?'输入搜索工作室':f.key==='keywords'?'搜索或输入关键词':f.key==='file_extensions'?'例如 iso、mkv、m2ts':'请选择，可输入搜索'" @search="q=>(f.key==='studios'||f.key==='keywords')&&searchOptions(f.key,q)"/>
    <p v-if="f.key==='actors'&&draft.actors.length" class="note">原姓名条件：{{ draft.actors.join('、') }} <HButton size="sm" variant="ghost" @click="draft.actors=[]">移除原姓名条件</HButton></p>
   </FieldRow>
   <FieldRow label="年份范围"><div class="range"><input v-model.number="draft.year_min" type="number" min="0" max="2099" placeholder="起始" aria-label="起始年份"/><span>至</span><input v-model.number="draft.year_max" type="number" min="0" max="2099" placeholder="结束" aria-label="结束年份"/></div></FieldRow>
   <FieldRow label="时长（分钟）"><div class="range"><input v-model.number="draft.runtime_min" type="number" min="0" placeholder="0" aria-label="最短时长"/><span>至</span><input v-model.number="draft.runtime_max" type="number" min="0" placeholder="∞" aria-label="最长时长"/></div></FieldRow>
   <FieldRow label="最低评分" hint="0 表示不限制"><HNumberInput v-model="draft.min_rating" :min="0" :max="10" :step="0.1"/></FieldRow>
  </div>
  <template #footer><HButton @click="editor=false">取消</HButton><HButton variant="primary" :loading="busy" @click="saveDraft">保存</HButton></template>
 </HModal>
 <DirPickerModal :key="folderAccount" :show="folderShow" mode="115" :initial="draft.target_account===folderAccount?draft.dir_name:''" :initial-cid="draft.target_account===folderAccount?draft.target_cid:undefined" :account="folderAccount" @update:show="folderShow=$event" @pick="pickedFolder" />
 <HModal v-model:show="nameShow" title="新建整理策略方案"><FieldRow label="策略名称"><HInput v-model="name" placeholder="方案名称"/></FieldRow><FieldRow label="媒体库" hint="创建后不可改绑，更换媒体库需移除方案后重建"><HSelect v-model="newLib" :options="libraries.filter(l=>!l.scheme_id).map(l=>({label:`${l.name}（${l.account_name||'主账号'}）`,value:l.id}))" placeholder="选择媒体库"/></FieldRow><template #footer><HButton variant="primary" @click="createScheme">保存</HButton></template></HModal>
</template>
<style scoped>
.directory-label{color:light-dark(#374151,#fff)}.directory-path{color:light-dark(#2563eb,#60a5fa)}
.rule-main .summary{display:flex;flex-wrap:wrap;gap:6px;margin-top:7px}
.condition-tag{--tag-color:light-dark(#475569,#cbd5e1);display:inline-flex;align-items:center;max-width:100%;padding:2px 7px;border:1px solid color-mix(in srgb,var(--tag-color) 48%,transparent);border-radius:5px;background:color-mix(in srgb,var(--tag-color) 11%,var(--surface));color:var(--tag-color);font-size:11px;line-height:1.65;overflow-wrap:anywhere}
.tag-logic{--tag-color:light-dark(#475569,#cbd5e1)}
.tag-actors{--tag-color:light-dark(#7c3aed,#c4b5fd)}
.tag-genres{--tag-color:light-dark(#2563eb,#93c5fd)}
.tag-countries{--tag-color:light-dark(#0f766e,#5eead4)}
.tag-languages{--tag-color:light-dark(#0369a1,#7dd3fc)}
.tag-studios{--tag-color:light-dark(#a16207,#fde047)}
.tag-keywords{--tag-color:light-dark(#a21caf,#f0abfc)}
.tag-ratings{--tag-color:light-dark(#be185d,#f9a8d4)}
.tag-extensions{--tag-color:light-dark(#4338ca,#a5b4fc)}
.tag-year{--tag-color:light-dark(#15803d,#86efac)}
.tag-runtime{--tag-color:light-dark(#c2410c,#fdba74)}
.tag-score{--tag-color:light-dark(#854d0e,#fcd34d)}
.tag-exclude{--tag-color:light-dark(#dc2626,#fca5a5);border-color:light-dark(#ef4444,#f87171);background:light-dark(#fef2f2,#451a1a)}
.rule-main .rule-directory{color:light-dark(#2563eb,#60a5fa)}.rule-main .summary{color:var(--success)}.rule-title .media-movie{color:var(--c-primary)}.rule-title .media-tv{color:light-dark(#7c3aed,#c4b5fd)}.rule-title .media-all{color:var(--warning)}

.rules{position:relative}.rules .rule{box-sizing:border-box}.drag-handle{display:flex;align-items:center;justify-content:center;flex:0 0 24px;width:24px;height:36px;border:0;background:transparent;color:var(--muted);cursor:grab;touch-action:none;border-radius:6px}.drag-handle:hover{background:var(--default);color:var(--accent)}.sorting-active .rule{will-change:transform}.rule.rule-dragging{background:var(--surface);box-shadow:0 12px 32px color-mix(in srgb,var(--foreground) 18%,transparent);outline:1px solid var(--accent);border-radius:10px;opacity:.96;cursor:grabbing;pointer-events:none}

.directory-picker{display:flex;align-items:center;gap:8px;flex-wrap:nowrap;width:100%;min-width:0}.directory-picker>:first-child{flex:1 1 0%;min-width:0;width:0}.directory-picker>:last-child{flex:0 0 auto;white-space:nowrap}

.rule-form :deep(.row-label){width:100px;font-size:13px;font-weight:400}.rule-form :deep(.row){gap:12px;padding:9px 0}.rule-form :deep(.row-control){max-width:none}.conditions-heading{display:flex;align-items:center;gap:12px;margin:18px 0 10px;color:var(--muted);font-size:12px}.conditions-heading::after{content:'';height:1px;background:var(--c-border);flex:1}.rule-form .range{display:flex;flex-wrap:nowrap;gap:0;border:1px solid var(--c-border);border-radius:6px;overflow:hidden;width:100%;background:var(--default)}.rule-form .range input{width:calc((100% - 40px)/2);max-width:none;min-width:0;height:36px;border:0;background:transparent;color:var(--foreground);padding:0 10px;outline:none;appearance:textfield}.range input::-webkit-inner-spin-button{appearance:none}.rule-form .range span{width:40px;text-align:center;color:var(--muted);border-inline:1px solid var(--c-border)}.rule-form .range:focus-within{outline:2px solid var(--focus)}

.actions,.manager-toolbar,.row-actions,.range,.stats{display:flex;align-items:center;gap:10px;flex-wrap:wrap}.actions>:first-child{min-width:200px}.note{font-size:12px;color:var(--c-text-3);line-height:1.7}.stats{margin:16px 0;font-size:15px;color:var(--c-text-1)}.rules{min-height:180px;overflow:visible;margin-top:16px}.rule{display:flex;align-items:center;gap:12px;padding:16px 8px;border-bottom:1px solid var(--c-border)}.rule.disabled{opacity:.65}.rule-main{flex:1;min-width:0}.rule-title{display:flex;align-items:center;gap:8px;flex-wrap:wrap;font-weight:600}.badge{border-radius:999px;padding:2px 8px;font-size:11px;background:var(--c-bg-raised);color:var(--c-text-2)}.handle{cursor:grab;color:var(--c-text-3)}.summary{overflow-wrap:anywhere}.empty{text-align:center;padding:50px;color:var(--c-text-3)}.range>*:not(span){max-width:160px}.chips{display:flex;flex-wrap:wrap;gap:6px;margin-bottom:8px}.chips button{border:1px solid var(--c-border);border-radius:999px;background:var(--c-bg-raised);color:var(--c-text-2);padding:4px 10px;cursor:pointer}.chips button.selected{background:var(--c-primary-soft);color:var(--c-primary)}.legacy{padding:12px;background:var(--c-bg-raised);border-radius:12px}.legacy pre{max-height:180px;overflow:auto;font-size:11px}@media(max-width:640px){.rule{flex-wrap:wrap}.row-actions{width:100%;justify-content:flex-end}}
</style>
