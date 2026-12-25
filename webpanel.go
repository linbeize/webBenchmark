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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/mem"
)

// Web 管理面板：单机压测模式下的仪表盘加遥控器。
//
// 它不是分布式模式那套带 CA 的控制台（那是 -master 的职责）。这里可以在浏览器里设置
// 目标、并发、协议、限速、流量上限等全部参数，一键开跑 / 停止，并实时看到吞吐、失败
// 分类、爬坡过程和本机 CPU / 内存。每次进程启动随机生成一个临时 token，登录后才能
// 看数据和操作，进程退出即失效。

type webPanel struct {
	token   string // 打印在终端里的登录 token
	session string // 登录后写进 cookie 的会话值，与 token 分开，cookie 泄露不等于 token 泄露

	mu        sync.Mutex
	lastBytes uint64
	lastTime  time.Time
	nowRate   float64
}

const panelCookie = "wb_panel"

func newWebPanel() (*webPanel, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("web panel token: %w", err)
	}
	return &webPanel{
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

func (p *webPanel) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.handleIndex)
	mux.HandleFunc("/api/login", p.handleLogin)
	mux.HandleFunc("/api/status", p.auth(p.handleStatus))
	mux.HandleFunc("/api/start", p.auth(p.handleStart))
	mux.HandleFunc("/api/stop", p.auth(p.handleStop))
	mux.HandleFunc("/api/limit", p.auth(p.handleLimit))
	return mux
}

// panelStep 是爬坡表的一行。
type panelStep struct {
	Conc     int     `json:"conc"`
	Rate     float64 `json:"rate"`
	RateText string  `json:"rateText"`
	PerConn  string  `json:"perConn"`
	Gain     float64 `json:"gain"`
	HasGain  bool    `json:"hasGain"`
	Failed   uint64  `json:"failed"`
}

// panelStatus 是 /api/status 的完整快照：计数、爬坡、限制、配置回显、本机负载。
type panelStatus struct {
	Running bool      `json:"running"`
	Target  string    `json:"target"`
	Probe   string    `json:"probe"`
	Config  runConfig `json:"config"`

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
	NowRate     float64 `json:"nowRate"`
	NowRateText string  `json:"nowRateText"`

	Conc     int         `json:"conc"`
	Phase    string      `json:"phase"`
	IsAuto   bool        `json:"isAuto"`
	Low      int         `json:"low"`
	High     int         `json:"high"`
	Best     float64     `json:"best"`
	BestText string      `json:"bestText"`
	PeakAt   int         `json:"peakAt"`
	Steps    []panelStep `json:"steps"`

	RateLimit int64  `json:"rateLimit"`
	RateText  string `json:"rateText"`
	MaxBytes  int64  `json:"maxBytes"`
	MaxText   string `json:"maxText"`
	CapHit    bool   `json:"capHit"`
	LastError string `json:"lastError"`

	ProcCPU float64 `json:"procCPU"`
	BusyCPU float64 `json:"busyCPU"`
	RSS     float64 `json:"rss"`
	MemPct  float64 `json:"memPct"`
}

// cpuForPanel 单独记一份上一次的 CPU 快照，供面板算整机占用率；
// 与终端 showStat 的采样相互独立，互不干扰。
var (
	panelCPUMu   sync.Mutex
	panelPrevCPU cpuSample
	panelHavePre bool
	panelSelf    = selfProcess()
)

func (p *webPanel) snapshot() panelStatus {
	running := engine.isRunning()
	cfg := engine.Config()

	engine.mu.Lock()
	startAt := engine.startAt
	probe := engine.probe
	target := engine.target
	engine.mu.Unlock()

	elapsed := 0.0
	if !startAt.IsZero() {
		elapsed = time.Since(startAt).Seconds()
	}
	loaded := stats.bytes.Load()
	var avg float64
	if elapsed > 0 {
		avg = float64(loaded) / elapsed
	}

	// 瞬时速率：拿两次 /api/status 之间的字节差除以时间差。前端每秒拉一次，天然就是"每秒"。
	p.mu.Lock()
	if !p.lastTime.IsZero() {
		if d := time.Since(p.lastTime).Seconds(); d > 0 {
			p.nowRate = float64(loaded-p.lastBytes) / d
		}
	}
	p.lastBytes, p.lastTime = loaded, time.Now()
	now := p.nowRate
	p.mu.Unlock()
	if !running {
		now = 0
	}

	view := modeSnapshot()
	rate := limits.Rate()
	max := limits.MaxBytes()

	steps := make([]panelStep, 0, len(view.steps))
	for _, s := range view.steps {
		perConn := 0.0
		if s.conc > 0 {
			perConn = s.rate / float64(s.conc)
		}
		steps = append(steps, panelStep{
			Conc: s.conc, Rate: s.rate, RateText: readableBytes(s.rate) + "/s",
			PerConn: readableBytes(perConn) + "/s", Gain: s.gain, HasGain: s.hasGain, Failed: s.failed,
		})
	}

	st := panelStatus{
		Running: running, Target: target, Probe: probe, Config: cfg,
		Bytes: loaded, BytesText: readableBytes(float64(loaded)),
		Requests: stats.requests.Load(), RawSent: stats.rawSent.Load(), Raw: cfg.Raw,
		Failed: stats.failed.Load(), TimedOut: stats.timedOut.Load(), Rejected: stats.rejected.Load(),
		Elapsed: elapsed, AvgRate: avg, AvgRateText: readableBytes(avg) + "/s",
		NowRate: now, NowRateText: readableBytes(now) + "/s",
		Conc: view.level, Phase: view.phase, IsAuto: view.isAuto,
		Low: view.low, High: view.high, Best: view.best, BestText: readableBytes(view.best) + "/s", PeakAt: view.peakAt,
		Steps:     steps,
		RateLimit: rate, RateText: limitText(rate, "/s"),
		MaxBytes: max, MaxText: limitText(max, ""),
		CapHit: limits.capHit.Load(), LastError: lastErrorMessage(),
	}

	procCPU, procRSS := panelSelf.sample()
	cur, haveCur := readCPUSample()
	panelCPUMu.Lock()
	busy, _ := cpuDelta(panelPrevCPU, panelHavePre, cur, haveCur)
	panelPrevCPU, panelHavePre = cur, haveCur
	panelCPUMu.Unlock()
	st.ProcCPU, st.BusyCPU, st.RSS = procCPU, busy, procRSS
	if vm, err := mem.VirtualMemory(); err == nil && vm != nil {
		st.MemPct = vm.UsedPercent
	}
	return st
}

func limitText(n int64, suffix string) string {
	if n <= 0 {
		return "unlimited"
	}
	return readableBytes(float64(n)) + suffix
}

func (p *webPanel) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p.snapshot())
}

// handleStart 从表单拼出一份配置并开跑。任何校验错误以 400 + 原因返回。
func (p *webPanel) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form: "+err.Error(), http.StatusBadRequest)
		return
	}

	atoi := func(key string, def int) int {
		if v := strings.TrimSpace(r.FormValue(key)); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
		return def
	}
	cfg := runConfig{
		Target:   r.FormValue("target"),
		Conc:     atoi("conc", 0),
		Referer:  r.FormValue("referer"),
		Proto:    firstNonEmpty(r.FormValue("proto"), "http1"),
		Raw:      r.FormValue("raw") == "on",
		Family:   firstNonEmpty(r.FormValue("family"), "4"),
		XFF:      r.FormValue("xff") == "on",
		Spoof:    r.FormValue("spoof") == "on",
		Timeout:  atoi("timeout", 30),
		NoReuse:  r.FormValue("noReuse") == "on",
		Post:     r.FormValue("post"),
		RandPost: r.FormValue("randPost") == "on",
		RandSize: atoi("randSize", 1024),
		IPs:      r.FormValue("ips"),
		Headers:  r.FormValue("headers"),
		MaxRate:  r.FormValue("maxRate"),
		MaxBytes: r.FormValue("maxBytes"),
		Country:  firstNonEmpty(r.FormValue("country"), "cn"),
	}
	if err := engine.Start(cfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.handleStatus(w, r)
}

func (p *webPanel) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	engine.Stop()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"stopped":true}`))
}

// handleLimit 在不停止压测的前提下即时调整限速 / 流量上限。
// 字段出现才会被设置；传空字符串表示"解除该项限制"。两个值都校验通过才生效。
func (p *webPanel) handleLimit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form: "+err.Error(), http.StatusBadRequest)
		return
	}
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
	p.handleStatus(w, r)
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
func serveWebPanel(ctx context.Context, addr string) error {
	p, err := newWebPanel()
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

// panelAddr 规范化面板地址：允许 ":8080"、"8080"、"host:port"。裸端口绑到本机。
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
