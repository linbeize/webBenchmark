package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Web 管理面板：本机压测模式下的一个只读 + 少量控制的小面板。
//
// 它不是分布式模式那套带登录和 CA 的控制台（那是 -master 的职责），而是单机跑压测时
// 的一块仪表盘：实时看吞吐，并且能在不重启进程的情况下调整限速、调整流量上限、
// 一键停止。每次启动随机生成一个临时 token，登录后才能看数据和操作，进程退出即失效。

type webPanel struct {
	startAt time.Time
	token   string // 打印在终端里的登录 token
	session string // 登录后写进 cookie 的会话值，与 token 分开，cookie 泄露不等于 token 泄露
}

const panelCookie = "wb_panel"

func newWebPanel(startAt time.Time) (*webPanel, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("web panel token: %w", err)
	}
	return &webPanel{
		startAt: startAt,
		token:   hex.EncodeToString(buf[:16]),
		session: hex.EncodeToString(buf[16:]),
	}, nil
}

func secretEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// sameOrigin 拦掉别的网页发起的跨站 POST。cookie 不区分端口，只靠 SameSite 不够。
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // curl 之类的非浏览器客户端不带 Origin
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

// auth 要求请求带有登录 cookie，或 Authorization: Bearer <token>（方便脚本调用）。
func (p *webPanel) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok := false
		if c, err := r.Cookie(panelCookie); err == nil {
			ok = secretEqual(c.Value, p.session)
		}
		if bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found && !ok {
			ok = secretEqual(bearer, p.token)
		}
		if !ok {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && !sameOrigin(r) {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// handleLogin 用终端里打印的 token 换一个会话 cookie。
func (p *webPanel) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !sameOrigin(r) || !secretEqual(strings.TrimSpace(r.PostFormValue("token")), p.token) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: panelCookie, Value: p.session, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

// routes 只有登录页外壳和登录接口是公开的，页面本身不含任何运行数据。
func (p *webPanel) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.handleIndex)
	mux.HandleFunc("/api/login", p.handleLogin)
	mux.HandleFunc("/api/stats", p.auth(p.handleStats))
	mux.HandleFunc("/api/limit", p.auth(p.handleLimit))
	mux.HandleFunc("/api/stop", p.auth(p.handleStop))
	return mux
}

// panelStats 是 /api/stats 返回的快照。字段名直接给前端 JS 用。
type panelStats struct {
	Target      string  `json:"target"`
	Bytes       uint64  `json:"bytes"`
	BytesText   string  `json:"bytesText"`
	Requests    uint64  `json:"requests"`
	RawSent     uint64  `json:"rawSent"`
	Raw         bool    `json:"raw"`
	Failed      uint64  `json:"failed"`
	TimedOut    uint64  `json:"timedOut"`
	Rejected    uint64  `json:"rejected"`
	Elapsed     float64 `json:"elapsed"`
	AvgRate     float64 `json:"avgRate"`
	AvgRateText string  `json:"avgRateText"`
	Conc        int     `json:"conc"`
	Phase       string  `json:"phase"`
	IsAuto      bool    `json:"isAuto"`
	RateLimit   int64   `json:"rateLimit"`
	RateText    string  `json:"rateText"`
	MaxBytes    int64   `json:"maxBytes"`
	MaxText     string  `json:"maxText"`
	CapHit      bool    `json:"capHit"`
	LastError   string  `json:"lastError"`
}

func (p *webPanel) snapshot() panelStats {
	elapsed := time.Since(p.startAt).Seconds()
	loaded := stats.bytes.Load()
	var avg float64
	if elapsed > 0 {
		avg = float64(loaded) / elapsed
	}
	view := modeSnapshot()
	rate := limits.Rate()
	max := limits.MaxBytes()

	rateText := "unlimited"
	if rate > 0 {
		rateText = readableBytes(float64(rate)) + "/s"
	}
	maxText := "unlimited"
	if max > 0 {
		maxText = readableBytes(float64(max))
	}

	return panelStats{
		Target:      getTargetURL(),
		Bytes:       loaded,
		BytesText:   readableBytes(float64(loaded)),
		Requests:    stats.requests.Load(),
		RawSent:     stats.rawSent.Load(),
		Raw:         *rawMode,
		Failed:      stats.failed.Load(),
		TimedOut:    stats.timedOut.Load(),
		Rejected:    stats.rejected.Load(),
		Elapsed:     elapsed,
		AvgRate:     avg,
		AvgRateText: readableBytes(avg) + "/s",
		Conc:        view.level,
		Phase:       view.phase,
		IsAuto:      view.isAuto,
		RateLimit:   rate,
		RateText:    rateText,
		MaxBytes:    max,
		MaxText:     maxText,
		CapHit:      limits.capHit.Load(),
		LastError:   lastErrorMessage(),
	}
}

func (p *webPanel) handleStats(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p.snapshot())
}

// handleLimit 应用新的限制值。rate / max 作为表单或查询参数传入，支持带单位的字符串。
// 字段出现才会被设置；传空字符串表示"解除该项限制"。
func (p *webPanel) handleLimit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form: "+err.Error(), http.StatusBadRequest)
		return
	}

	// 两个值都校验通过才生效，避免只改了一半却返回错误。
	rates, setRate := r.Form["rate"]
	maxes, setMax := r.Form["max"]
	var rate, max int64
	var err error
	if setRate {
		if rate, err = parseSize(rates[0]); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if setMax {
		if max, err = parseSize(maxes[0]); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if setRate {
		limits.SetRate(rate)
	}
	if setMax {
		limits.SetMaxBytes(max)
	}
	p.handleStats(w, r)
}

func (p *webPanel) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	limits.Stop()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"stopped":true}`))
}

func (p *webPanel) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(panelHTML))
}

// serveWebPanel 在 addr 上起一个 HTTP 服务，随 ctx 结束而关闭。
// 绑定失败直接返回错误，让调用方决定是否致命。
func serveWebPanel(ctx context.Context, addr string, startAt time.Time) error {
	p, err := newWebPanel(startAt)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("web panel listen %s: %w", addr, err)
	}
	srv := &http.Server{Handler: p.routes(), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "web panel: %v\n", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	bound := ln.Addr().(*net.TCPAddr)
	host := bound.IP.String()
	if bound.IP.IsUnspecified() {
		host = "127.0.0.1" // 监听所有网卡时，给一个本机能直接点开的地址
	}
	base := fmt.Sprintf("http://%s/", net.JoinHostPort(host, fmt.Sprint(bound.Port)))
	// token 放在 # 后面：浏览器不会把它发给服务器，也就不会进代理或访问日志。
	fmt.Fprintf(os.Stderr, "web panel: %s\n  login token: %s\n  direct link: %s#token=%s\n", base, p.token, base, p.token)
	if !bound.IP.IsLoopback() {
		fmt.Fprintf(os.Stderr, "warning: web panel listens on %s over plain http; the token can be sniffed on an untrusted network\n", bound)
	}
	return nil
}

// panelAddr 规范化 -web 的取值：允许 ":8080"、"8080"、"host:port"。
func panelAddr(spec string) string {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return ""
	}
	if !strings.Contains(spec, ":") {
		return "127.0.0.1:" + spec
	}
	return spec
}

const panelHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>webBenchmark panel</title>
<style>
 :root{color-scheme:dark light}
 body{font:14px/1.5 system-ui,Segoe UI,Arial,sans-serif;margin:0;background:#0f1115;color:#e6e6e6}
 header{padding:16px 20px;background:#171a21;border-bottom:1px solid #262b35}
 header h1{margin:0;font-size:16px;font-weight:600}
 header .target{color:#8aa0c8;font-size:12px;word-break:break-all;margin-top:4px}
 main{padding:20px;max-width:860px;margin:0 auto}
 .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin-bottom:20px}
 .card{background:#171a21;border:1px solid #262b35;border-radius:8px;padding:14px}
 .card .k{color:#8a94a6;font-size:12px}
 .card .v{font-size:20px;font-weight:600;margin-top:4px}
 .card .v small{font-size:12px;color:#8a94a6;font-weight:400}
 fieldset{background:#171a21;border:1px solid #262b35;border-radius:8px;padding:14px 16px;margin-bottom:16px}
 legend{color:#8a94a6;padding:0 6px}
 label{display:inline-block;min-width:120px;color:#b7c0cf}
 input[type=text]{background:#0f1115;border:1px solid #39404d;color:#e6e6e6;border-radius:6px;padding:6px 8px;width:140px}
 .row{margin:8px 0;display:flex;align-items:center;gap:10px;flex-wrap:wrap}
 button{background:#2d6cdf;color:#fff;border:0;border-radius:6px;padding:8px 14px;cursor:pointer;font-size:13px}
 button:hover{background:#3b7bef}
 button.stop{background:#c0392b}
 button.stop:hover{background:#d54433}
 .hint{color:#6f7888;font-size:12px}
 .err{color:#ff8a80;min-height:18px;font-size:12px;margin-top:6px}
 .badge{display:inline-block;background:#262b35;border-radius:4px;padding:2px 8px;font-size:12px;color:#9fd0a0}
 [hidden]{display:none!important}
</style>
</head>
<body>
<header>
 <h1>webBenchmark panel</h1>
 <div class="target" id="target">-</div>
</header>
<main id="login" hidden>
 <fieldset>
  <legend>Login</legend>
  <form class="row" id="login_form">
   <label for="token_in">Token</label>
   <input type="password" id="token_in" placeholder="printed in the terminal" autocomplete="off" style="width:280px">
   <button>Log in</button>
  </form>
  <div class="err" id="login_msg"></div>
 </fieldset>
</main>
<main id="panel" hidden>
 <div class="grid">
  <div class="card"><div class="k">Now (avg)</div><div class="v" id="rate">0B/s</div></div>
  <div class="card"><div class="k">Downloaded</div><div class="v" id="bytes">0B</div></div>
  <div class="card"><div class="k">Requests</div><div class="v" id="req">0</div></div>
  <div class="card"><div class="k">Failed</div><div class="v" id="failed">0 <small id="failbd"></small></div></div>
  <div class="card"><div class="k">Concurrency</div><div class="v" id="conc">0 <small id="phase"></small></div></div>
  <div class="card"><div class="k">Elapsed</div><div class="v" id="elapsed">0s</div></div>
 </div>

 <fieldset>
  <legend>Limits</legend>
  <div class="row">
   <label for="rate_in">Speed limit</label>
   <input type="text" id="rate_in" placeholder="e.g. 10MB or blank">
   <span class="hint">bytes/sec, blank = unlimited. now: <span class="badge" id="rate_now">-</span></span>
  </div>
  <div class="row">
   <label for="max_in">Traffic cap</label>
   <input type="text" id="max_in" placeholder="e.g. 1GB or blank">
   <span class="hint">total bytes, stops when reached. now: <span class="badge" id="max_now">-</span></span>
  </div>
  <div class="row">
   <button id="apply">Apply limits</button>
   <button class="stop" id="stop">Stop benchmark</button>
  </div>
  <div class="err" id="msg"></div>
 </fieldset>
</main>
<script>
let filled = false;
function show(ok){
 document.getElementById('login').hidden = ok;
 document.getElementById('panel').hidden = !ok;
}
async function login(token){
 const msg = document.getElementById('login_msg'); msg.textContent='';
 try{
  const r = await fetch('api/login',{method:'POST',body:new URLSearchParams({token:token})});
  if(!r.ok){ show(false); msg.textContent = await r.text(); return; }
  document.getElementById('token_in').value='';
  await refresh();
 }catch(e){ msg.textContent = 'request failed'; }
}
async function refresh(){
 try{
  const r = await fetch('api/stats');
  if(r.status === 401){ show(false); return; }
  const d = await r.json();
  show(true);
  if(!filled){
   // 预填当前值，只改其中一项时不会把另一项误清成不限。
   document.getElementById('rate_in').value = d.rateLimit ? d.rateText : '';
   document.getElementById('max_in').value = d.maxBytes ? d.maxText : '';
   filled = true;
  }
  document.getElementById('target').textContent = d.target || '(no target)';
  document.getElementById('rate').textContent = d.avgRateText;
  document.getElementById('bytes').textContent = d.bytesText;
  document.getElementById('req').textContent = d.raw ? (d.rawSent + ' sent') : d.requests;
  document.getElementById('failed').textContent = d.failed;
  let bd = [];
  if(d.timedOut) bd.push('timeout:'+d.timedOut);
  if(d.rejected) bd.push('rejected:'+d.rejected);
  document.getElementById('failbd').textContent = bd.length ? '('+bd.join(',')+')' : '';
  document.getElementById('conc').textContent = d.conc;
  document.getElementById('phase').textContent = (d.isAuto?'auto ':'')+d.phase+(d.capHit?' · capped':'');
  document.getElementById('elapsed').textContent = Math.round(d.elapsed)+'s';
  document.getElementById('rate_now').textContent = d.rateText;
  document.getElementById('max_now').textContent = d.maxText;
 }catch(e){ /* server likely stopped */ }
}
async function apply(){
 const msg = document.getElementById('msg'); msg.textContent='';
 const body = new URLSearchParams();
 body.append('rate', document.getElementById('rate_in').value.trim());
 body.append('max', document.getElementById('max_in').value.trim());
 try{
  const r = await fetch('api/limit',{method:'POST',body:body});
  if(!r.ok){ msg.textContent = await r.text(); return; }
  refresh();
 }catch(e){ msg.textContent = 'request failed'; }
}
async function stop(){
 if(!confirm('Stop the benchmark?')) return;
 try{ await fetch('api/stop',{method:'POST'}); }catch(e){}
}
document.getElementById('apply').addEventListener('click', apply);
document.getElementById('stop').addEventListener('click', stop);
document.getElementById('login_form').addEventListener('submit', e => { e.preventDefault(); login(document.getElementById('token_in').value.trim()); });
const linked = new URLSearchParams(location.hash.slice(1)).get('token');
if(linked){ history.replaceState(null,'',location.pathname); login(linked); } else { refresh(); }
setInterval(() => { if(!document.getElementById('panel').hidden) refresh(); }, 1000);

</script>
</body>
</html>`
