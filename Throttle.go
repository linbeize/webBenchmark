package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 流量与速率的限制在这里集中管理，HTTP 与 raw 两条下载路径都通过 accountBytes 汇入。
//
// 设计目标有两个，都是"测速工具"场景下的真实需求：
//   - 限制总流量：按量计费的机器上，一次压测跑掉几十 GB 是真金白银，必须能设一个
//     硬上限，到量就自己停，而不是靠人盯着 Ctrl+C。
//   - 限制速度：既是"别把别人家服务器打爆"的收敛阀，也是"别把本机出口占满"的礼貌阀。
//     用一个所有 worker 共享的令牌桶做聚合限速，而不是给每条连接单独限，
//     否则并发一变速率就跟着漂。

// limitControl 持有当前的流量/速率上限与压测生命周期的取消句柄。
type limitControl struct {
	mu   sync.Mutex
	cond *sync.Cond

	rate int64 // 聚合速率上限，字节/秒；0 表示不限速

	// 令牌桶状态，只在持有 mu 时访问。
	tokens float64
	last   time.Time

	maxBytes atomic.Int64 // 总流量上限，字节；0 表示不限

	ctx    context.Context
	cancel context.CancelFunc
	capHit atomic.Bool
}

// limits 是进程级的唯一实例。未初始化时各方法都是无操作，
// 这样没开任何限制、也没开 Web 面板时，热路径上不产生任何额外开销。
var limits = &limitControl{}

// init 在压测开始前绑定取消句柄，并记下初始的两个上限。
func (c *limitControl) init(ctx context.Context, cancel context.CancelFunc, rate, maxBytes int64) {
	c.mu.Lock()
	c.cond = sync.NewCond(&c.mu)
	c.ctx = ctx
	c.cancel = cancel
	c.rate = rate
	c.last = time.Now()
	c.tokens = float64(rate) // 允许一秒的突发，避免启动瞬间被过度削平
	c.mu.Unlock()
	c.maxBytes.Store(maxBytes)
}

func (c *limitControl) active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancel != nil
}

// SetRate 动态调整聚合速率上限（字节/秒），0 表示解除限速。供 Web 面板调用。
func (c *limitControl) SetRate(rate int64) {
	if rate < 0 {
		rate = 0
	}
	c.mu.Lock()
	c.rate = rate
	// 重设桶：按新速率重新给一秒的突发额度，避免沿用旧速率攒下的巨量令牌，
	// 刚放宽限速的一瞬间喷出一大段不受控的流量。
	c.tokens = float64(rate)
	c.last = time.Now()
	c.mu.Unlock()
	if c.cond != nil {
		c.cond.Broadcast()
	}
}

// SetMaxBytes 动态调整总流量上限（字节），0 表示解除。
// 如果当前已下载量已经超过新上限，立即触发停止。
func (c *limitControl) SetMaxBytes(max int64) {
	if max < 0 {
		max = 0
	}
	c.maxBytes.Store(max)
	if max > 0 && stats.bytes.Load() >= uint64(max) {
		c.trip()
	}
}

func (c *limitControl) Rate() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rate
}

func (c *limitControl) MaxBytes() int64 { return c.maxBytes.Load() }

// Stop 由 Web 面板的"停止"按钮调用：取消压测上下文，让所有 worker 收工。
func (c *limitControl) Stop() {
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// trip 在总流量到顶时只触发一次停止。
func (c *limitControl) trip() {
	if !c.capHit.CompareAndSwap(false, true) {
		return
	}
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		fmt.Printf("\nlimit: traffic cap %s reached, stopping\n", readableBytes(float64(c.maxBytes.Load())))
		cancel()
	}
}

// accountBytes 是两条下载路径唯一的记账入口：累加总字节、检查流量上限、按需限速。
// n<=0 时直接返回，热路径上零开销。
// touch 可为 nil；限速等待期间会定期调用它，避免主动等待被空闲看门当成超时。
func accountBytes(n int, touch func()) {
	if n <= 0 {
		return
	}
	total := stats.bytes.Add(uint64(n))
	limits.onBytes(total, n, touch)
}

func (c *limitControl) onBytes(total uint64, n int, touch func()) {
	if max := c.maxBytes.Load(); max > 0 && total >= uint64(max) {
		c.trip()
	}
	c.waitRate(n, touch)
}

// waitRate 是共享令牌桶：桶里不够 n 个令牌就睡到够为止。
//
// 所有 worker 共用一个桶，所以限的是聚合速率，与并发数无关。令牌允许欠账
// （tokens 变负），这样后续的读会一起分摊等待，整体速率就被压在设定值上。
func (c *limitControl) waitRate(n int, touch func()) {
	c.mu.Lock()
	if c.cond == nil || c.rate <= 0 {
		c.mu.Unlock()
		return
	}
	now := time.Now()
	if c.last.IsZero() {
		c.last = now
	}
	rate := float64(c.rate)
	c.tokens += now.Sub(c.last).Seconds() * rate
	c.last = now
	if c.tokens > rate { // 突发额度封顶在一秒
		c.tokens = rate
	}
	c.tokens -= float64(n)
	var sleep time.Duration
	if c.tokens < 0 {
		sleep = time.Duration(-c.tokens / rate * float64(time.Second))
	}
	c.mu.Unlock()

	for sleep > 0 {
		step := min(sleep, 250*time.Millisecond)
		if !waitOrDone(c.ctx, step) {
			return
		}
		sleep -= step
		if touch != nil {
			touch()
		}
	}
}

// parseSize 解析带单位的字节数，如 "1GB"、"500m"、"1.5MiB"、"1024"。
// 单位大小写不敏感，k/m/g/t/p 均按 1024 进制；可带或不带结尾的 "b"/"ib"。
// 空串返回 0（表示不限）。也容忍结尾的 "/s"、"ps"，方便速率直接复用它。
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	lower := strings.ToLower(s)
	lower = strings.TrimSuffix(lower, "/s")
	lower = strings.TrimSuffix(lower, "ps")
	lower = strings.TrimSpace(lower)
	if lower == "" {
		return 0, fmt.Errorf("invalid size %q", s)
	}

	// 把末尾的单位字母切出来。
	i := len(lower)
	for i > 0 {
		ch := lower[i-1]
		if ch >= '0' && ch <= '9' || ch == '.' {
			break
		}
		i--
	}
	numPart := strings.TrimSpace(lower[:i])
	unit := strings.TrimSpace(lower[i:])
	if numPart == "" {
		return 0, fmt.Errorf("invalid size %q: missing number", s)
	}

	num, err := strconv.ParseFloat(numPart, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %v", s, err)
	}
	if num < 0 {
		return 0, fmt.Errorf("invalid size %q: must be >= 0", s)
	}

	unit = strings.TrimSuffix(unit, "ib")
	unit = strings.TrimSuffix(unit, "b")
	var mult float64 = 1
	switch unit {
	case "":
		mult = 1
	case "k":
		mult = 1 << 10
	case "m":
		mult = 1 << 20
	case "g":
		mult = 1 << 30
	case "t":
		mult = 1 << 40
	case "p":
		mult = 1 << 50
	default:
		return 0, fmt.Errorf("invalid size %q: unknown unit %q", s, unit)
	}
	return int64(num * mult), nil
}
