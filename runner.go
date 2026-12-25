package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// runner 把"一轮压测"变成可以随时启动 / 停止的对象，这是 Web 面板能在进程不退出的
// 前提下反复开跑、换目标、改参数的基础。
//
// 旧的 main() 把目标解析、worker 启动、wg.Wait 直接写死在一条直线上：跑完或被取消
// 进程就结束。面板模式要求相反——进程常驻，一轮停了还能起下一轮，所以这里用一个父
// ctx（随信号结束）派生出每轮独立的子 ctx，停止只取消子 ctx，父 ctx 留给面板服务。
type runner struct {
	parent context.Context

	mu      sync.Mutex
	running bool
	cfg     runConfig
	opts    *benchOptions
	target  string
	probe   string
	startAt time.Time
	cancel  context.CancelFunc
	done    chan struct{} // 当前这轮全部 worker 收工后关闭
}

var engine = &runner{cfg: defaultRunConfig()}

// runConfig 是面板与命令行共用的一份压测配置，字段可直接 JSON 序列化给前端。
type runConfig struct {
	Target   string `json:"target"`
	Conc     int    `json:"conc"` // 0 = 自动爬坡
	Referer  string `json:"referer"`
	Proto    string `json:"proto"` // http1 / http2 / http3
	Raw      bool   `json:"raw"`
	Family   string `json:"family"` // 4 / 6 / any
	XFF      bool   `json:"xff"`
	Spoof    bool   `json:"spoof"`
	Timeout  int    `json:"timeout"` // 空闲超时秒数
	NoReuse  bool   `json:"noReuse"`
	Post     string `json:"post"`
	RandPost bool   `json:"randPost"`
	RandSize int    `json:"randSize"`
	IPs      string `json:"ips"`     // 逗号分隔的自定义 IP
	Headers  string `json:"headers"` // 每行一个 key:value
	MaxRate  string `json:"maxRate"`
	MaxBytes string `json:"maxBytes"`
	Country  string `json:"country"`
}

func defaultRunConfig() runConfig {
	return runConfig{
		Conc: 0, Proto: "http1", Family: "4", XFF: true,
		Timeout: 30, RandSize: 1024, Country: "cn",
	}
}

func (e *runner) bind(parent context.Context) { e.parent = parent }

func (e *runner) isRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

// Config 返回当前（或最近一次 / 默认）配置，面板用它预填表单。
func (e *runner) Config() runConfig {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// Done 返回当前这轮的结束信号；没有在跑时返回一个已关闭的 channel。
func (e *runner) Done() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.done == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return e.done
}

// Start 校验配置、重置上一轮的所有计数与状态，然后拉起 worker。
func (e *runner) Start(cfg runConfig) error {
	opts, target, maxRate, maxBytes, err := buildRun(cfg)
	if err != nil {
		return err
	}

	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return errors.New("a benchmark is already running; stop it first")
	}

	// 每轮都从零开始：计数、错误记录、爬坡状态全部清空，否则面板上第二轮会累加第一轮。
	stats.reset()
	resetErrors()
	resetMode()
	setTargetURL(target)

	runCtx, cancel := context.WithCancel(e.parent)
	limits.init(runCtx, cancel, maxRate, maxBytes)

	done := make(chan struct{})
	e.cfg, e.opts, e.target = cfg, opts, target
	e.cancel, e.startAt, e.running, e.done = cancel, time.Now(), true, done
	e.mu.Unlock()

	if opts.xforwardfor || opts.proxySpoof {
		go preloadCountryCIDR(firstNonEmpty(cfg.Country, "cn"))
	}

	// 协议探测只是信息性输出，放在后台，不阻塞启动。
	go func() {
		report, _ := probeProtocol(target)
		e.mu.Lock()
		e.probe = report
		e.mu.Unlock()
	}()

	go e.supervise(runCtx, opts, cfg, done)
	return nil
}

// supervise 拉起这一轮的 worker 并等它们收工，收工后把 running 置回 false。
func (e *runner) supervise(ctx context.Context, opts *benchOptions, cfg runConfig, done chan struct{}) {
	var wg sync.WaitGroup

	if opts.raw {
		opts.rawBudget = rawEncryptedSize(probeContentLength(opts, e.target, opts.referer))
		if opts.rawBudget == 0 {
			fmt.Fprintln(os.Stderr, "raw: response size unknown, re-requests are driven by idle time")
		}
	}

	if cfg.Conc <= 0 {
		start := autoStartConcurrency
		if len(opts.customIP) > start {
			start = len(opts.customIP)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			runAutoRamp(ctx, opts, &wg, start)
		}()
	} else {
		routines := cfg.Conc
		if len(opts.customIP) > routines {
			routines = len(opts.customIP)
		}
		setFixedConcurrency(routines)
		worker := runBenchmark
		if opts.raw {
			worker = runRawBenchmark
		}
		for i := 0; i < routines; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				worker(ctx, opts, getTargetURL)
			}()
		}
	}

	wg.Wait()
	e.mu.Lock()
	e.running = false
	e.mu.Unlock()
	close(done)
}

// Stop 取消当前这轮的 ctx，让所有 worker 收工。父 ctx 不受影响，面板继续在线。
func (e *runner) Stop() {
	e.mu.Lock()
	cancel := e.cancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// buildRun 把一份配置翻成校验过的 benchOptions、目标、限速与流量上限。
// 它同时是命令行与面板的唯一校验入口：面板传来的任何非法值都在这里被挡下。
func buildRun(cfg runConfig) (opts *benchOptions, target string, maxRate, maxBytes int64, err error) {
	target = strings.TrimSpace(cfg.Target)
	if target == "" {
		return nil, "", 0, 0, errors.New("set a target url first, e.g. https://example.com")
	}
	if err = validateTarget(target); err != nil {
		return nil, "", 0, 0, err
	}
	if cfg.Conc < 0 {
		return nil, "", 0, 0, fmt.Errorf("concurrency must be >= 0 (0 = auto), got %d", cfg.Conc)
	}
	if cfg.RandSize < 0 {
		return nil, "", 0, 0, fmt.Errorf("random post size must be >= 0, got %d", cfg.RandSize)
	}
	if cfg.Timeout < 0 {
		return nil, "", 0, 0, fmt.Errorf("timeout must be >= 0, got %d", cfg.Timeout)
	}

	mode, err := parseProto(cfg.Proto)
	if err != nil {
		return nil, "", 0, 0, err
	}
	if cfg.Raw && mode != protoHTTP1 {
		return nil, "", 0, 0, errors.New("raw mode speaks http1 only; set protocol to http1")
	}

	ips, err := parseIPList(cfg.IPs)
	if err != nil {
		return nil, "", 0, 0, err
	}
	hdrs, err := parseHeaderBlock(cfg.Headers)
	if err != nil {
		return nil, "", 0, 0, err
	}
	if maxRate, err = parseSize(cfg.MaxRate); err != nil {
		return nil, "", 0, 0, fmt.Errorf("speed limit: %w", err)
	}
	if maxBytes, err = parseSize(cfg.MaxBytes); err != nil {
		return nil, "", 0, 0, fmt.Errorf("traffic cap: %w", err)
	}

	opts = &benchOptions{
		postContent:    cfg.Post,
		randomPost:     cfg.RandPost,
		randomSize:     cfg.RandSize,
		referer:        strings.TrimSpace(cfg.Referer),
		xforwardfor:    cfg.XFF,
		customIP:       ips,
		headers:        hdrs,
		noReuse:        cfg.NoReuse,
		timeout:        time.Duration(cfg.Timeout) * time.Second,
		family:         familyFromString(cfg.Family),
		proxySpoof:     cfg.Spoof,
		proto:          mode,
		recvBuf:        *rcvBuf, // 命令行专属调优项，面板不暴露，默认 0 = 内核自适应
		raw:            cfg.Raw,
		rampStep:       *rampStep,
		rampMinGain:    *rampGain,
		rampRefineGain: *rampRefineGain,
		rampWindow:     time.Duration(*rampWindow) * time.Second,
		rampNoDuel:     !*rampDuelFlag,
	}
	return opts, target, maxRate, maxBytes, nil
}

func familyFromString(s string) ipFamily {
	switch strings.TrimSpace(s) {
	case "6", "ipv6", "IPv6":
		return familyIPv6
	case "any", "":
		return familyAny
	default:
		return familyIPv4
	}
}

func (f ipFamily) short() string {
	switch f {
	case familyIPv6:
		return "6"
	case familyAny:
		return "any"
	default:
		return "4"
	}
}

// parseIPList 解析逗号分隔的自定义 IP，沿用命令行 -i 的校验：非空、不能把端口写进来。
func parseIPList(s string) (ipArray, error) {
	var out ipArray
	for _, raw := range strings.Split(s, ",") {
		ip := strings.TrimSpace(raw)
		if ip == "" {
			continue
		}
		if strings.Contains(ip, ":") && net.ParseIP(ip) == nil {
			return nil, fmt.Errorf("ip %q looks like it contains a port; pass the bare ip and keep the port in the target url", ip)
		}
		out = append(out, ip)
	}
	return out, nil
}

// parseHeaderBlock 把"每行一个 key:value"解析成 headersList，空行忽略。
func parseHeaderBlock(s string) (headersList, error) {
	var out headersList
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("header %q must be in key:value form", line)
		}
		out = append(out, header{key: strings.TrimSpace(k), value: strings.TrimSpace(v)})
	}
	return out, nil
}

func headerBlock(list headersList) string {
	var b strings.Builder
	for _, h := range list {
		fmt.Fprintf(&b, "%s:%s\n", h.key, h.value)
	}
	return b.String()
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
