package main

import (
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	loginGuardMaxFails    = 3                // 连续登录错误达到此次数即封锁
	loginGuardMaxAccounts = 5                // 窗口期内尝试不同账号达到此数量即封锁
	loginGuardWindow      = 15 * time.Minute // 账号枚举统计窗口
	loginGuardBlockTime   = 15 * time.Minute // 封锁时长
	loginGuardMaxEntries  = 10000            // 内存表最大 IP 数，防 OOM
	rateLimiterMaxEntries = 10000            // 限频表最大 key 数，防 OOM
)

type loginFailure struct {
	account string
	at      time.Time
}

type ipLoginState struct {
	failures     []loginFailure // 窗口期内的失败记录（成功即清零）
	blockedUntil time.Time
	lastSeen     time.Time
}

// ipLoginGuard 内存版登录保护：按客户端 IP 统计连续失败次数与账号枚举行为，
// 触发规则后临时封锁 IP，期满自动解除，不落库。
type ipLoginGuard struct {
	mu     sync.Mutex
	states map[string]*ipLoginState
}

var loginGuard = &ipLoginGuard{states: make(map[string]*ipLoginState)}

// isLoopbackHost 判断地址是否为本机回环地址。
func isLoopbackHost(host string) bool {
	if host == "127.0.0.1" || host == "::1" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// clientIP 解析真实客户端 IP。
// 仅当直连对端为本机回环（同机反代）时读取代理头：
// 1. 优先读取反代覆盖写入的 X-Real-IP；
// 2. 否则从 X-Forwarded-For 右侧（反代最后追加的可信端）向左取第一个非回环合法 IP，
//    防止攻击者通过伪造最左值 X-Forwarded-For: 127.0.0.1 绕过防爆破或封锁他人 IP。
func clientIP(req *http.Request) string {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		host = req.RemoteAddr
	}
	if isLoopbackHost(host) {
		if xri := strings.TrimSpace(req.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil && !ip.IsLoopback() {
				return ip.String()
			}
		}
		if xff := req.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				if ip := net.ParseIP(candidate); ip != nil && !ip.IsLoopback() {
					return ip.String()
				}
			}
		}
	}
	return host
}

// loginGuardSkip 本机直连回环地址不执行登录保护策略（本机调试、健康检查等场景）
func loginGuardSkip(ip string) bool {
	return isLoopbackHost(ip)
}

func (g *ipLoginGuard) blocked(ip string) bool {
	if loginGuardSkip(ip) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	st, ok := g.states[ip]
	if !ok {
		return false
	}
	if time.Now().Before(st.blockedUntil) {
		return true
	}
	if !st.blockedUntil.IsZero() {
		delete(g.states, ip)
	}
	return false
}

// recordSuccess 登录成功后清零该 IP 的失败记录
func (g *ipLoginGuard) recordSuccess(ip string) {
	if loginGuardSkip(ip) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.states, ip)
}

// pruneLocked 在表超限时清理已过期条目，防止内存无限增长。
func (g *ipLoginGuard) pruneLocked(now time.Time) {
	if len(g.states) < loginGuardMaxEntries {
		return
	}
	cutoff := now.Add(-loginGuardWindow)
	for k, st := range g.states {
		if !st.blockedUntil.IsZero() && now.After(st.blockedUntil) {
			delete(g.states, k)
			continue
		}
		if st.blockedUntil.IsZero() && st.lastSeen.Before(cutoff) {
			delete(g.states, k)
		}
	}
	// 若仍超限（遭遇极端洪泛），淘汰部分最旧未封锁记录
	if len(g.states) >= loginGuardMaxEntries {
		removed := 0
		for k, st := range g.states {
			if st.blockedUntil.IsZero() {
				delete(g.states, k)
				removed++
				if removed >= loginGuardMaxEntries/4 {
					break
				}
			}
		}
	}
}

// recordFailure 记录一次登录失败，命中封锁规则时返回 true
func (g *ipLoginGuard) recordFailure(ip, account string) bool {
	if loginGuardSkip(ip) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	st := g.states[ip]
	if st == nil {
		g.pruneLocked(now)
		st = &ipLoginState{}
		g.states[ip] = st
	}
	st.lastSeen = now

	// 只保留统计窗口内的失败记录
	cutoff := now.Add(-loginGuardWindow)
	kept := st.failures[:0]
	for _, f := range st.failures {
		if f.at.After(cutoff) {
			kept = append(kept, f)
		}
	}
	account = strings.ToUpper(strings.TrimSpace(account))
	st.failures = append(kept, loginFailure{account: account, at: now})

	// 规则1：窗口期内同一账号连续登录错误达到上限，封锁 IP（成功登录会清零）
	sameAccountFails := 0
	accounts := make(map[string]struct{}, loginGuardMaxAccounts)
	for _, f := range st.failures {
		accounts[f.account] = struct{}{}
		if f.account == account {
			sameAccountFails++
		}
	}
	if sameAccountFails >= loginGuardMaxFails {
		st.blockedUntil = now.Add(loginGuardBlockTime)
		st.failures = nil
		log.Printf("登录保护：IP %v 连续 %v 次登录错误，封锁 %v", ip, loginGuardMaxFails, loginGuardBlockTime)
		return true
	}

	// 规则2：窗口期内用多个不同账号（呼号或手机号）尝试登录，封锁 IP
	if len(accounts) >= loginGuardMaxAccounts {
		st.blockedUntil = now.Add(loginGuardBlockTime)
		st.failures = nil
		log.Printf("登录保护：IP %v 在 %v 内尝试 %v 个不同账号登录，封锁 %v",
			ip, loginGuardWindow, loginGuardMaxAccounts, loginGuardBlockTime)
		return true
	}

	return false
}

// rateLimiter 简单的单 key 滑动窗口限频器，用于未认证接口的防刷
type rateLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	records map[string][]time.Time
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, records: make(map[string][]time.Time)}
}

// allow 记录一次请求并返回是否放行；超限时请求不计入窗口
func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	if len(l.records) >= rateLimiterMaxEntries {
		for k, times := range l.records {
			if len(times) == 0 || !times[len(times)-1].After(cutoff) {
				delete(l.records, k)
			}
		}
	}

	kept := l.records[key][:0]
	for _, t := range l.records[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.records[key] = kept
		return false
	}
	l.records[key] = append(kept, now)
	return true
}
