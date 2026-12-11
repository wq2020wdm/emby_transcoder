package proxy

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/transcode"
)

const (
	dashboardPrefix     = "/emby_transcoder"
	dashboardCookieName = "emby_transcoder_session"
	dashboardSessionTTL = 12 * time.Hour
)

type dashboardAuthStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

type dashboardStatus struct {
	UpdatedAt time.Time                 `json:"updated_at"`
	Sessions  []transcode.SessionStatus `json:"sessions"`
}

func newDashboardAuthStore() *dashboardAuthStore {
	return &dashboardAuthStore{sessions: make(map[string]time.Time)}
}

func isDashboardPath(path string) bool {
	return path == dashboardPrefix || path == dashboardPrefix+"/" || strings.HasPrefix(path, dashboardPrefix+"/")
}

func (s *Server) serveDashboard(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == dashboardPrefix+"/login":
		s.dashboardLogin(w, r)
	case r.URL.Path == dashboardPrefix+"/logout":
		s.dashboardLogout(w, r)
	case r.URL.Path == dashboardPrefix+"/api/status":
		if !s.dashboardAuthorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.dashboardStatus(w)
	case r.URL.Path == dashboardPrefix+"/api/config":
		if !s.dashboardAuthorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.dashboardConfig(w, r)
	case r.URL.Path == dashboardPrefix+"/api/restart":
		if !s.dashboardAuthorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.dashboardRestart(w, r)
	case r.URL.Path == dashboardPrefix || r.URL.Path == dashboardPrefix+"/":
		if strings.TrimSpace(s.cfg.Server.DashboardPassword) == "" {
			http.Error(w, "dashboard password is not configured", http.StatusServiceUnavailable)
			return
		}
		if s.dashboardAuthorized(r) {
			writeDashboardHTML(w, dashboardHTML)
			return
		}
		writeDashboardHTML(w, dashboardLoginHTML)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) dashboardLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid login request", http.StatusBadRequest)
		return
	}
	password := r.Form.Get("password")
	if !s.dashboardPasswordValid(password) {
		writeDashboardHTMLStatus(w, dashboardLoginFailedHTML, http.StatusUnauthorized)
		return
	}
	if s.setDashboardSession(w, r) {
		http.Redirect(w, r, dashboardPrefix, http.StatusSeeOther)
	}
}

func (s *Server) dashboardLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if cookie, err := r.Cookie(dashboardCookieName); err == nil {
		s.dashboard.mu.Lock()
		delete(s.dashboard.sessions, cookie.Value)
		s.dashboard.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     dashboardCookieName,
		Value:    "",
		Path:     dashboardPrefix,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   dashboardSecureCookie(r),
	})
	http.Redirect(w, r, dashboardPrefix, http.StatusSeeOther)
}

func (s *Server) dashboardAuthorized(r *http.Request) bool {
	if s.dashboard == nil {
		return false
	}
	cookie, err := r.Cookie(dashboardCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	now := time.Now()
	s.dashboard.mu.Lock()
	defer s.dashboard.mu.Unlock()
	expires, ok := s.dashboard.sessions[cookie.Value]
	if !ok || now.After(expires) {
		delete(s.dashboard.sessions, cookie.Value)
		return false
	}
	return true
}

func (s *Server) setDashboardSession(w http.ResponseWriter, r *http.Request) bool {
	if s.dashboard == nil {
		s.dashboard = newDashboardAuthStore()
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		http.Error(w, "cannot create dashboard session", http.StatusInternalServerError)
		return false
	}
	id := hex.EncodeToString(raw)
	expires := time.Now().Add(dashboardSessionTTL)
	s.dashboard.mu.Lock()
	for existing, existingExpiry := range s.dashboard.sessions {
		if time.Now().After(existingExpiry) {
			delete(s.dashboard.sessions, existing)
		}
	}
	s.dashboard.sessions[id] = expires
	s.dashboard.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     dashboardCookieName,
		Value:    id,
		Path:     dashboardPrefix,
		Expires:  expires,
		MaxAge:   int(dashboardSessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   dashboardSecureCookie(r),
	})
	return true
}

func dashboardSecureCookie(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) dashboardPasswordValid(candidate string) bool {
	expected := s.cfg.Server.DashboardPassword
	if expected == "" || len(candidate) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

func (s *Server) dashboardStatus(w http.ResponseWriter) {
	status := dashboardStatus{UpdatedAt: time.Now(), Sessions: []transcode.SessionStatus{}}
	if s.transcodeManager != nil {
		status.Sessions = s.transcodeManager.StatusSnapshot()
		sort.Slice(status.Sessions, func(i, j int) bool { return status.Sessions[i].ID < status.Sessions[j].ID })
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) dashboardConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		editable := s.cfg
		if strings.TrimSpace(s.configPath) != "" {
			loaded, err := config.Load(s.configPath)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			editable = loaded
		}
		editable.Path = ""
		editable.Server.DashboardPassword = ""
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(editable)
	case http.MethodPut:
		if strings.TrimSpace(s.configPath) == "" {
			http.Error(w, "configuration file path is not available", http.StatusServiceUnavailable)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cannot read configuration", http.StatusBadRequest)
			return
		}
		next, err := config.Parse(data)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if next.Server.DashboardPassword == "" {
			next.Server.DashboardPassword = s.cfg.Server.DashboardPassword
		}
		next.Path = s.configPath
		if err := config.Save(s.configPath, next); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	default:
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodPut)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) dashboardRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.restartFunc == nil {
		http.Error(w, "service restart is not available", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, `{"ok":true}`)
	go func() {
		time.Sleep(250 * time.Millisecond)
		s.restartOnce.Do(s.restartFunc)
	}()
}

func writeDashboardHTML(w http.ResponseWriter, page string) {
	writeDashboardHTMLStatus(w, page, http.StatusOK)
}

func writeDashboardHTMLStatus(w http.ResponseWriter, page string, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, page)
}

const dashboardLoginHTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Emby Transcoder 登录</title><style>
body{margin:0;background:#0b1220;color:#e5edf8;font:15px system-ui;display:grid;place-items:center;min-height:100vh}
.card{width:min(420px,calc(100% - 40px));background:#131d2f;border:1px solid #263653;border-radius:16px;padding:28px;box-shadow:0 20px 60px #0008}
h1{margin:0 0 8px;font-size:24px}.muted{color:#8fa3bf;margin-bottom:22px}input{box-sizing:border-box;width:100%;padding:12px;border-radius:9px;border:1px solid #344766;background:#09111f;color:white}
button{width:100%;margin-top:14px;padding:12px;border:0;border-radius:9px;background:#2dd4bf;color:#04201d;font-weight:700;cursor:pointer}
</style></head><body><form class="card" method="post" action="/emby_transcoder/login"><h1>Emby Transcoder</h1><div class="muted">输入配置文件中的后台密码</div><input name="password" type="password" required autocomplete="current-password" placeholder="后台密码"><button>进入状态页</button></form></body></html>`

const dashboardLoginFailedHTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>登录失败</title><style>body{background:#0b1220;color:#e5edf8;font:15px system-ui;display:grid;place-items:center;min-height:100vh}.card{background:#131d2f;padding:28px;border-radius:16px}a{color:#2dd4bf}</style></head>
<body><div class="card"><h2>密码错误</h2><p><a href="/emby_transcoder">返回重试</a></p></div></body></html>`

const dashboardHTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Emby Transcoder</title><style>
:root{color-scheme:dark}*{box-sizing:border-box}body{margin:0;background:#08111f;color:#e8f0fb;font:14px system-ui,-apple-system,sans-serif}
header{display:flex;align-items:center;justify-content:space-between;padding:18px 24px;border-bottom:1px solid #20314c;background:#0d1728}.actions{display:flex;gap:6px;align-items:center}.actions form{margin:0}
h1{font-size:20px;margin:0}.sub,.muted{color:#8297b5}.sub{font-size:12px;margin-top:4px}button{background:#1c2b42;color:#cbd8ea;border:1px solid #344966;border-radius:8px;padding:8px 12px;cursor:pointer}
main{max-width:1100px;margin:auto;padding:22px}.section-title{font-size:14px;color:#89a0bf;margin:8px 0 12px}.sessions{display:grid;gap:14px}.card,.config-card{background:#101b2d;border:1px solid #243753;border-radius:14px;padding:18px}
.session-head{display:flex;justify-content:space-between;gap:12px}.badge{padding:4px 9px;border-radius:999px;background:#263850;color:#a9bad1;font-size:12px}.badge.active{background:#123f3b;color:#5eead4}.badge.error{background:#4b2028;color:#fda4af}
.metrics{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:14px;margin:18px 0}.metric{background:#0b1525;border:1px solid #243753;border-radius:10px;padding:12px}.metric b{display:block;font-size:21px;margin-top:8px}
.chart-head,.legend{display:flex;justify-content:space-between;gap:10px;color:#8fa5c3;font-size:12px}.legend{flex-wrap:wrap;justify-content:flex-start;margin-top:8px}.tank{position:relative;height:14px;margin:10px 0;border-radius:999px;background:#162438;overflow:hidden}.tank-fill{height:100%;background:linear-gradient(90deg,#22d3ee,#2dd4bf)}.tank .mark{position:absolute;top:0;bottom:0;width:2px;background:#fbbf24}.spark{display:block;width:100%;height:44px}
.hidden{display:none}.config-card textarea{width:100%;min-height:520px;resize:vertical;background:#08111f;color:#dce8f8;border:1px solid #344966;border-radius:10px;padding:14px;font:13px ui-monospace,monospace;line-height:1.5;margin-top:12px}.config-actions{display:flex;gap:10px;margin-top:12px}.primary{background:#123f3b;color:#5eead4}.danger{background:#4b2028;color:#fda4af}.message{min-height:20px;margin-top:10px;color:#8fa3bf}.empty{text-align:center;padding:35px;color:#8297b5}@media(max-width:700px){header{align-items:flex-start;gap:10px;flex-direction:column}.metrics{grid-template-columns:1fr}}
</style></head><body><header><div><h1>Emby Transcoder</h1><div class="sub" id="updated">正在连接状态服务…</div></div><div class="actions"><button type="button" id="statusTab">状态</button><button type="button" id="configTab">配置</button><button type="button" id="langButton">EN</button><form method="post" action="/emby_transcoder/logout"><button id="logoutButton">退出</button></form></div></header>
<main><section id="statusView"><div class="section-title" id="sessionsTitle">NAS 转码</div><div class="sessions" id="sessions"></div></section><section id="configView" class="hidden"><div class="section-title" id="configTitle">服务配置</div><div class="config-card"><div class="muted" id="configHint">后台密码留空表示保持原密码。保存后点击重启服务使配置生效。</div><textarea id="configText" spellcheck="false"></textarea><div class="config-actions"><button type="button" class="primary" id="saveConfig">保存配置</button><button type="button" class="danger" id="restartService">重启服务</button></div><div class="message" id="configMessage"></div></div></section></main>
<script>
const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const rate=n=>{n=Number(n||0);if(n>=1048576)return(n/1048576).toFixed(2)+' MiB/s';if(n>=1024)return(n/1024).toFixed(1)+' KiB/s';return n.toFixed(0)+' B/s'};
const bytes=n=>{n=Number(n||0);if(n>=1073741824)return(n/1073741824).toFixed(2)+' GiB';if(n>=1048576)return(n/1048576).toFixed(1)+' MiB';return(n/1024).toFixed(1)+' KiB'};
const seconds=n=>{n=Number(n||0);if(n>=60)return Math.floor(n/60)+'m '+(n%60).toFixed(0)+'s';return n.toFixed(0)+'s'};
const messages={
 zh:{status:'状态',config:'配置',logout:'退出',sessions:'NAS 转码',configTitle:'服务配置',configHint:'后台密码留空表示保持原密码。保存后点击重启服务使配置生效。',save:'保存配置',restart:'重启服务',connecting:'正在连接状态服务…',updated:'最后更新 ',unavailable:'状态服务暂时不可用',noSessions:'当前没有 NAS 转码任务',speed:'转码速度',upload:'HLS 上传',total:'累计发送',buffer:'转码缓冲',pause:' / 暂停 ',generated:'已生成 ',duration:'片长 ',resume:'恢复 ',loadConfigError:'读取配置失败',saved:'配置已保存，重启后生效',saveError:'保存失败：',restartConfirm:'确定要重启服务吗？当前转码任务会中断。',restarting:'服务正在重启…',restartError:'重启失败：'},
 en:{status:'Status',config:'Config',logout:'Log out',sessions:'NAS Transcoding',configTitle:'Service Configuration',configHint:'Leave the dashboard password empty to keep the current password. Restart the service after saving.',save:'Save Configuration',restart:'Restart Service',connecting:'Connecting to status service…',updated:'Last updated ',unavailable:'Status service unavailable',noSessions:'No active NAS transcode sessions',speed:'Transcode speed',upload:'HLS Upload',total:'Total sent',buffer:'Transcode Buffer',pause:' / pause ',generated:'Generated ',duration:'Duration ',resume:'Resume ',loadConfigError:'Failed to load configuration',saved:'Configuration saved; restart to apply',saveError:'Save failed: ',restartConfirm:'Restart the service? Active transcodes will be interrupted.',restarting:'Service is restarting…',restartError:'Restart failed: '}
};
let lang=localStorage.getItem('emby-transcoder-lang')||((navigator.language||'').toLowerCase().startsWith('zh')?'zh':'en');
const t=k=>(messages[lang]&&messages[lang][k])||k;
const states={zh:{running:'转码中',idle:'空闲',paused:'已暂停',error:'错误',exited:'已结束'},en:{running:'Transcoding',idle:'Idle',paused:'Paused',error:'Error',exited:'Exited'}};
const hist=new Map();let lastData=null;
function spark(values){const max=Math.max(1,...values);const points=values.map((v,i)=>(2+i*116/Math.max(values.length-1,1)).toFixed(1)+','+(34-v/max*32).toFixed(1)).join(' ');return '<svg class="spark" viewBox="0 0 120 36" preserveAspectRatio="none"><polyline fill="none" stroke="#22d3ee" stroke-width="1.8" points="'+points+'"/></svg>'}
function render(data){
 lastData=data;document.getElementById('updated').textContent=t('updated')+new Date(data.updated_at).toLocaleTimeString();
 const sessions=data.sessions||[],live=new Set(sessions.map(s=>s.id));for(const id of hist.keys()){if(!live.has(id))hist.delete(id)}
 document.getElementById('sessions').innerHTML=sessions.length?sessions.map(s=>{
  const values=hist.get(s.id)||[];values.push(Math.max(0,Number(s.buffer_seconds)||0));if(values.length>90)values.shift();hist.set(s.id,values);
  const pause=Math.max(1,Number(s.buffer_pause_seconds)||300),fill=Math.min(100,100*values[values.length-1]/pause),resume=Math.min(100,100*(Number(s.buffer_resume_seconds)||0)/pause);
  const state=(states[lang]&&states[lang][s.state])||s.state;
  return '<div class="card"><div class="session-head"><div><b>'+esc(s.video_name||s.id)+'</b><div class="muted">'+esc(s.hardware_pipeline||'software')+'</div></div><span class="badge '+(s.state==='running'?'active':s.state==='error'?'error':'')+'">'+esc(state)+'</span></div><div class="metrics"><div class="metric">'+t('speed')+'<b>'+Number(s.transcode_speed||0).toFixed(2)+'×</b></div><div class="metric">'+t('upload')+'<b>'+rate(s.upload_bps)+'</b></div><div class="metric">'+t('total')+'<b>'+bytes(s.uploaded_bytes)+'</b></div></div><div class="chart-head"><b>'+t('buffer')+'</b><span>'+seconds(s.buffer_seconds)+t('pause')+seconds(pause)+'</span></div><div class="tank"><div class="tank-fill" style="width:'+fill.toFixed(1)+'%"></div><i class="mark" style="left:'+resume.toFixed(1)+'%"></i></div>'+spark(values)+'<div class="legend"><span>'+t('generated')+seconds(s.generated_seconds)+'</span><span>'+t('duration')+seconds(s.runtime_seconds)+'</span><span>'+t('resume')+seconds(s.buffer_resume_seconds)+'</span></div></div>';
 }).join(''):'<div class="card empty">'+t('noSessions')+'</div>';
}
function applyLanguage(){
 document.documentElement.lang=lang==='zh'?'zh-CN':'en';
 for(const [id,key] of [['statusTab','status'],['configTab','config'],['logoutButton','logout'],['sessionsTitle','sessions'],['configTitle','configTitle'],['configHint','configHint'],['saveConfig','save'],['restartService','restart']])document.getElementById(id).textContent=t(key);
 document.getElementById('langButton').textContent=lang==='zh'?'EN':'中文';if(lastData)render(lastData);else document.getElementById('updated').textContent=t('connecting');
}
async function refresh(){try{const r=await fetch('/emby_transcoder/api/status',{cache:'no-store'});if(r.status===401){location.reload();return}if(!r.ok)throw new Error();render(await r.json())}catch(e){document.getElementById('updated').textContent=t('unavailable')}}
async function loadConfig(){const message=document.getElementById('configMessage');try{const r=await fetch('/emby_transcoder/api/config',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());document.getElementById('configText').value=JSON.stringify(await r.json(),null,2);message.textContent=''}catch(e){message.textContent=t('loadConfigError')+': '+e.message}}
document.getElementById('statusTab').onclick=()=>{document.getElementById('statusView').classList.remove('hidden');document.getElementById('configView').classList.add('hidden')};
document.getElementById('configTab').onclick=()=>{document.getElementById('statusView').classList.add('hidden');document.getElementById('configView').classList.remove('hidden');loadConfig()};
document.getElementById('langButton').onclick=()=>{lang=lang==='zh'?'en':'zh';localStorage.setItem('emby-transcoder-lang',lang);applyLanguage()};
document.getElementById('saveConfig').onclick=async()=>{const message=document.getElementById('configMessage');try{const value=JSON.parse(document.getElementById('configText').value);const r=await fetch('/emby_transcoder/api/config',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(value)});if(!r.ok)throw new Error(await r.text());message.textContent=t('saved')}catch(e){message.textContent=t('saveError')+e.message}};
document.getElementById('restartService').onclick=async()=>{if(!confirm(t('restartConfirm')))return;const message=document.getElementById('configMessage');try{const r=await fetch('/emby_transcoder/api/restart',{method:'POST'});if(!r.ok)throw new Error(await r.text());message.textContent=t('restarting');setTimeout(()=>location.reload(),2500)}catch(e){message.textContent=t('restartError')+e.message}};
applyLanguage();refresh();setInterval(refresh,1000);
</script></body></html>`
