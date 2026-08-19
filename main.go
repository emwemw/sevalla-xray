package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Config struct { ID int64 `json:"id"`; Name string `json:"name"`; UUID string `json:"uuid"`; Token string `json:"token"`; LimitGB float64 `json:"limit_gb"`; Enabled bool `json:"enabled"`; UploadBytes int64 `json:"upload_bytes"`; DownloadBytes int64 `json:"download_bytes"`; TotalBytes int64 `json:"total_bytes"`; CreatedAt string `json:"created_at"` }

type Server struct { db *sql.DB; mu sync.Mutex; xray *exec.Cmd }

func main() {
	dataDir := getenv("DATA_DIR", "/data")
	if err := os.MkdirAll(dataDir, 0755); err != nil { log.Fatal(err) }
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "dashboard.db")); if err != nil { log.Fatal(err) }
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS configs (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, uuid TEXT NOT NULL UNIQUE, token TEXT NOT NULL UNIQUE, limit_gb REAL NOT NULL DEFAULT 0, enabled INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL)`); if err != nil { log.Fatal(err) }
	s := &Server{db: db}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.page)
	mux.HandleFunc("/api/configs", s.auth(s.configs))
	mux.HandleFunc("/api/configs/create", s.auth(s.createConfig))
	mux.HandleFunc("/api/configs/delete", s.auth(s.deleteConfig))
	mux.HandleFunc("/api/configs/toggle", s.auth(s.toggleConfig))
	mux.HandleFunc("/api/stats", s.auth(s.stats))
	mux.HandleFunc("/sub/", s.subscription)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request){ w.WriteHeader(http.StatusOK); _, _ = w.Write([]byte("ok")) })
	port := getenv("PORT", "8080")
	log.Printf("dashboard listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc { return func(w http.ResponseWriter, r *http.Request) { pass := os.Getenv("ADMIN_PASSWORD"); if pass == "" { next(w,r); return }; u,p,ok := r.BasicAuth(); if !ok || u != "admin" || p != pass { w.Header().Set("WWW-Authenticate", `Basic realm="Xray Dashboard"`); http.Error(w,"unauthorized",401); return }; next(w,r) } }
func getenv(k,d string) string { if v:=os.Getenv(k); v!="" { return v }; return d }
func uuid() string { b:=make([]byte,16); if _,e:=rand.Read(b); e!=nil { panic(e) }; b[6]=(b[6]&0x0f)|0x40; b[8]=(b[8]&0x3f)|0x80; return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",b[0:4],b[4:6],b[6:8],b[8:10],b[10:16]) }
func token() string { b:=make([]byte,24); if _,e:=rand.Read(b);e!=nil{panic(e)}; return hex.EncodeToString(b) }

func (s *Server) configs(w http.ResponseWriter,r *http.Request){ rows,err:=s.db.Query(`SELECT id,name,uuid,token,limit_gb,enabled,created_at FROM configs ORDER BY id DESC`); if err!=nil{http.Error(w,err.Error(),500);return}; defer rows.Close(); out:=[]Config{}; for rows.Next(){var c Config; var en int; if err:=rows.Scan(&c.ID,&c.Name,&c.UUID,&c.Token,&c.LimitGB,&en,&c.CreatedAt);err!=nil{http.Error(w,err.Error(),500);return};c.Enabled=en==1; c.UploadBytes,c.DownloadBytes=s.readStats(c.UUID); c.TotalBytes=c.UploadBytes+c.DownloadBytes; out=append(out,c)}; jsonResp(w,out) }
func (s *Server) createConfig(w http.ResponseWriter,r *http.Request){ var in struct{Name string `json:"name"`; LimitGB float64 `json:"limit_gb"`}; if json.NewDecoder(r.Body).Decode(&in)!=nil || strings.TrimSpace(in.Name)=="" {http.Error(w,"name is required",400);return}; if in.LimitGB<0{in.LimitGB=0}; u,t:=uuid(),token(); _,err:=s.db.Exec(`INSERT INTO configs(name,uuid,token,limit_gb,enabled,created_at) VALUES(?,?,?,?,1,?)`,strings.TrimSpace(in.Name),u,t,in.LimitGB,time.Now().UTC().Format(time.RFC3339));if err!=nil{http.Error(w,err.Error(),500);return}; if err:=s.reloadXray();err!=nil{http.Error(w,"saved, but xray reload failed: "+err.Error(),500);return}; jsonResp(w,map[string]any{"uuid":u,"token":t}) }
func (s *Server) deleteConfig(w http.ResponseWriter,r *http.Request){id,_:=strconv.ParseInt(r.URL.Query().Get("id"),10,64); if id<1{http.Error(w,"invalid id",400);return}; _,err:=s.db.Exec(`DELETE FROM configs WHERE id=?`,id);if err!=nil{http.Error(w,err.Error(),500);return};_ = s.reloadXray();jsonResp(w,map[string]bool{"ok":true})}
func (s *Server) toggleConfig(w http.ResponseWriter,r *http.Request){id,_:=strconv.ParseInt(r.URL.Query().Get("id"),10,64);if id<1{http.Error(w,"invalid id",400);return};_,err:=s.db.Exec(`UPDATE configs SET enabled=CASE enabled WHEN 1 THEN 0 ELSE 1 END WHERE id=?`,id);if err!=nil{http.Error(w,err.Error(),500);return};_ = s.reloadXray();jsonResp(w,map[string]bool{"ok":true})}

func (s *Server) reloadXray() error { s.mu.Lock(); defer s.mu.Unlock(); cfg,err:=s.buildXrayConfig();if err!=nil{return err}; if err=os.WriteFile("/tmp/xray-config.json",cfg,0644);err!=nil{return err}; if s.xray!=nil && s.xray.Process!=nil { _=s.xray.Process.Kill(); _,_=s.xray.Process.Wait() }; s.xray=exec.Command("xray","run","-config","/tmp/xray-config.json"); s.xray.Stdout=os.Stdout;s.xray.Stderr=os.Stderr;return s.xray.Start() }
func (s *Server) buildXrayConfig()([]byte,error){ rows,err:=s.db.Query(`SELECT uuid,name,enabled FROM configs`);if err!=nil{return nil,err};defer rows.Close(); clients:=[]map[string]any{}; for rows.Next(){var u,n string;var en int;if rows.Scan(&u,&n,&en)!=nil{continue};if en==1{clients=append(clients,map[string]any{"id":u,"level":0,"email":n})}}; port:=getenv("XRAY_PORT",getenv("PORT","8080")); path:=strings.TrimPrefix(getenv("WS_PATH","ray"),"/"); stats:=map[string]any{"log":map[string]string{"loglevel":"warning"},"stats":map[string]any{},"policy":map[string]any{"levels":map[string]any{"0":map[string]any{"statsUserUplink":true,"statsUserDownlink":true}},"system":{"statsInboundUplink":true,"statsInboundDownlink":true}},"inbounds":[]any{map[string]any{"port":mustInt(port),"listen":"0.0.0.0","protocol":"vless","settings":map[string]any{"clients":clients,"decryption":"none"},"streamSettings":map[string]any{"network":"ws","wsSettings":map[string]any{"path":"/"+path}}}},"outbounds":[]any{map[string]any{"protocol":"freedom"}}}; return json.MarshalIndent(stats,"","  ")}
func mustInt(v string)int{n,_:=strconv.Atoi(v);if n==0{n=8080};return n}

func (s *Server) readStats(uuid string)(int64,int64){ cmd:=exec.Command("xray","api","statsquery","--server=127.0.0.1:10085", "-pattern","user>>>"+uuid+">>>traffic"); out,err:=cmd.Output();if err!=nil{return 0,0}; var v struct{Stat []struct{Name string `json:"name"`;Value int64 `json:"value"`} `json:"stat"`};if json.Unmarshal(out,&v)!=nil{return 0,0};var up,down int64;for _,x:=range v.Stat{if strings.Contains(x.Name,"uplink"){up=x.Value};if strings.Contains(x.Name,"downlink"){down=x.Value}};return up,down}
func (s *Server) stats(w http.ResponseWriter,r *http.Request){cs:=[]Config{}; rows,_:=s.db.Query(`SELECT id,name,uuid,token,limit_gb,enabled,created_at FROM configs`);if rows!=nil{defer rows.Close();for rows.Next(){var c Config;var en int;if rows.Scan(&c.ID,&c.Name,&c.UUID,&c.Token,&c.LimitGB,&en,&c.CreatedAt)==nil{c.Enabled=en==1;c.UploadBytes,c.DownloadBytes=s.readStats(c.UUID);c.TotalBytes=c.UploadBytes+c.DownloadBytes;cs=append(cs,c)}}};var total int64;for _,c:=range cs{total+=c.TotalBytes};jsonResp(w,map[string]any{"configs":cs,"total_bytes":total})}
func (s *Server) subscription(w http.ResponseWriter,r *http.Request){tok:=strings.TrimPrefix(r.URL.Path,"/sub/");var name,uuid string;err:=s.db.QueryRow(`SELECT name,uuid FROM configs WHERE token=? AND enabled=1`,tok).Scan(&name,&uuid);if err!=nil{http.NotFound(w,r);return};host:=r.Host; ws:=getenv("WS_PATH","ray");port:=getenv("XRAY_PORT",getenv("PORT","8080"));_ = port; v:=fmt.Sprintf("vless://%s@%s:443?encryption=none&security=tls&type=ws&path=/%s#%s",uuid,host,strings.TrimPrefix(ws,"/"),name);w.Header().Set("Content-Type","text/plain; charset=utf-8");_,_=w.Write([]byte(v+"\n"))}
func jsonResp(w http.ResponseWriter,v any){w.Header().Set("Content-Type","application/json");_=json.NewEncoder(w).Encode(v)}

var pageTpl=template.Must(template.New("page").Parse(pageHTML))
func(s *Server)page(w http.ResponseWriter,r *http.Request){_ = pageTpl.Execute(w,nil)}

const pageHTML=`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Xray Dashboard</title><style>body{font-family:Inter,system-ui;margin:0;background:#0b1020;color:#e8edf7}main{max-width:1100px;margin:40px auto;padding:0 20px}.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:14px}.card,.config{background:#121a2d;border:1px solid #24304a;border-radius:16px;padding:18px}.value{font-size:28px;font-weight:700;margin-top:8px}.configs{margin-top:22px;display:grid;gap:12px}.row{display:flex;justify-content:space-between;gap:12px;align-items:center}.muted{color:#8d9ab4;font-size:13px}button,input{border:1px solid #33415f;background:#0d1425;color:#fff;border-radius:9px;padding:10px 12px}button{cursor:pointer}.primary{background:#5b6cff;border-color:#5b6cff}.bar{height:8px;background:#26324c;border-radius:8px;margin:12px 0}.bar i{display:block;height:100%;background:#6d7cff;border-radius:8px}.actions{display:flex;gap:8px;flex-wrap:wrap}form{display:flex;gap:8px;flex-wrap:wrap;margin-top:18px}@media(max-width:700px){.grid{grid-template-columns:1fr}}</style></head><body><main><div class="row"><div><h1>Xray Dashboard</h1><div class="muted">Config & traffic manager</div></div></div><div class="grid"><div class="card"><div class="muted">Configs</div><div id="count" class="value">-</div></div><div class="card"><div class="muted">Active</div><div id="active" class="value">-</div></div><div class="card"><div class="muted">Total traffic</div><div id="total" class="value">-</div></div></div><div class="card" style="margin-top:14px"><h2>Create config</h2><form onsubmit="create(event)"><input id="name" placeholder="Name (e.g. iPhone)" required><input id="limit" type="number" min="0" step="0.1" placeholder="Limit GB (0 = unlimited)"><button class="primary">Generate & Create</button></form></div><div id="list" class="configs"></div></main><script>const $=x=>document.querySelector(x);const fmt=b=>{if(!b)return'0 B';let u=['B','KB','MB','GB','TB'],i=0;while(b>=1024&&i<4){b/=1024;i++}return b.toFixed(i?2:0)+' '+u[i]};async function load(){let r=await fetch('/api/stats'),d=await r.json();$('#count').textContent=d.configs.length;$('#active').textContent=d.configs.filter(x=>x.enabled).length;$('#total').textContent=fmt(d.total_bytes);$('#list').innerHTML=d.configs.map(c=>{let pct=c.limit_gb?Math.min(100,c.total_bytes/(c.limit_gb*1024**3)*100):0;return `<div class="config"><div class="row"><div><h3>${esc(c.name)}</h3><div class="muted">${c.enabled?'🟢 Active':'⚪ Disabled'} · ${esc(c.uuid)}</div></div><div class="actions"><button onclick="sub('${c.token}')">Copy Sub</button><button onclick="toggle(${c.id})">${c.enabled?'Disable':'Enable'}</button><button onclick="del(${c.id})">Delete</button></div></div><p>Used: <b>${fmt(c.total_bytes)}</b>${c.limit_gb?' / '+c.limit_gb+' GB':''}</p>${c.limit_gb?`<div class="bar"><i style="width:${pct}%"></i></div><div class="muted">${pct.toFixed(1)}% · ↑ ${fmt(c.upload_bytes)} · ↓ ${fmt(c.download_bytes)}</div>`:`<div class="muted">↑ ${fmt(c.upload_bytes)} · ↓ ${fmt(c.download_bytes)}</div>`}</div>`}).join('')}function esc(s){return s.replace(/[&<>"']/g,m=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[m]))}async function create(e){e.preventDefault();await fetch('/api/configs/create',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:$('#name').value,limit_gb:+$('#limit').value||0})});$('#name').value='';$('#limit').value='';load()}async function toggle(id){await fetch('/api/configs/toggle?id='+id,{method:'POST'});load()}async function del(id){if(confirm('Delete this config?')){await fetch('/api/configs/delete?id='+id,{method:'POST'});load()}}async function sub(t){let u=location.origin+'/sub/'+t;navigator.clipboard.writeText(u);alert('Subscription copied:\n'+u)}load();setInterval(load,10000)</script></body></html>`
