package service

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"livems/internal/pkg/logger"
)

// 登录防暴力破解规则（状态保存在进程内存中，服务重启后清零）。
//
//   - 同一 IP + 同一账号：连续输错 guardAccountMaxFails 次进入冷却，冷却时长按 guardAccountLocks 逐级递增
//     （1 分钟 → 5 分钟 → 15 分钟封顶）；登录成功或 guardEscalateReset 内未再触发冷却则恢复为第一档。
//     按「IP + 账号」而不是只按账号计数：别人在外网乱试密码不会把管理员本人锁在门外。
//   - 同一 IP（不论账号）：guardFailWindow 内累计输错 guardIPMaxFails 次，该 IP 冷却 guardIPLock，
//     防止换着用户名批量尝试。
//   - 冷却期间不再校验密码（即使密码正确也拒绝），直接返回剩余等待时间。
const (
	guardAccountMaxFails = 5
	guardFailWindow      = 15 * time.Minute // 超过该时间没有新的失败，失败次数清零
	guardIPMaxFails      = 20
	guardIPLock          = 15 * time.Minute
	guardEscalateReset   = time.Hour
	guardSweepEvery      = time.Minute
)

// guardAccountLocks 同一 IP + 账号连续触发冷却时的冷却时长（最后一档封顶）。
var guardAccountLocks = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// LoginLockedError 登录处于冷却期（接口返回 HTTP 429）。
type LoginLockedError struct {
	RetryAfter time.Duration
	msg        string
}

func (e *LoginLockedError) Error() string { return e.msg }

// RetryAfterSeconds 剩余冷却秒数（向上取整，至少 1 秒）。
func (e *LoginLockedError) RetryAfterSeconds() int {
	s := int((e.RetryAfter + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return s
}

func newLockedError(left time.Duration, reason string) *LoginLockedError {
	e := &LoginLockedError{RetryAfter: left}
	e.msg = fmt.Sprintf("%s，请 %s后再试", reason, humanDuration(time.Duration(e.RetryAfterSeconds())*time.Second))
	return e
}

// humanDuration 把时长格式化为「N 秒」「N 分钟」「N 分 M 秒」。
func humanDuration(d time.Duration) string {
	s := int((d + time.Second - 1) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d 秒", s)
	case s%60 == 0:
		return fmt.Sprintf("%d 分钟", s/60)
	default:
		return fmt.Sprintf("%d 分 %d 秒", s/60, s%60)
	}
}

type guardEntry struct {
	fails       int
	lastFail    time.Time
	lockedUntil time.Time
	lockLevel   int // 已连续触发冷却的次数，决定下一次冷却时长
	lastLock    time.Time
}

// LoginGuard 登录失败计数与冷却。
type LoginGuard struct {
	mu        sync.Mutex
	now       func() time.Time
	entries   map[string]*guardEntry
	lastSweep time.Time
}

// NewLoginGuard 创建登录防暴力破解器。
func NewLoginGuard() *LoginGuard {
	return &LoginGuard{now: time.Now, entries: map[string]*guardEntry{}}
}

func guardIPKey(ip string) string { return "ip|" + guardIP(ip) }

func guardAccountKey(ip, username string) string {
	return "acct|" + guardIP(ip) + "|" + strings.ToLower(strings.TrimSpace(username))
}

func guardIP(ip string) string {
	if ip == "" {
		return "-"
	}
	return ip
}

// Check 登录前检查：处于冷却期时返回 *LoginLockedError。
func (g *LoginGuard) Check(ip, username string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if e := g.entries[guardIPKey(ip)]; e != nil && now.Before(e.lockedUntil) {
		return newLockedError(e.lockedUntil.Sub(now), "该 IP 登录失败次数过多")
	}
	if e := g.entries[guardAccountKey(ip, username)]; e != nil && now.Before(e.lockedUntil) {
		return newLockedError(e.lockedUntil.Sub(now), "密码错误次数过多")
	}
	return nil
}

// Fail 记录一次登录失败。触发冷却时返回 *LoginLockedError，否则返回带剩余次数的「用户名或密码错误」。
func (g *LoginGuard) Fail(ip, username string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.sweep(now)

	ie := g.entry(guardIPKey(ip), now)
	ae := g.entry(guardAccountKey(ip, username), now)
	ie.fails++
	ie.lastFail = now
	ae.fails++
	ae.lastFail = now

	if ie.fails >= guardIPMaxFails {
		ie.fails = 0
		ie.lockedUntil = now.Add(guardIPLock)
		logger.Warn("登录防护：IP %s 在 %s 内累计输错 %d 次，冷却 %s", guardIP(ip), humanDuration(guardFailWindow), guardIPMaxFails, humanDuration(guardIPLock))
		return newLockedError(guardIPLock, "该 IP 登录失败次数过多")
	}
	if ae.fails >= guardAccountMaxFails {
		d := g.nextAccountLock(ae, now)
		ae.lockLevel++
		ae.lastLock = now
		ae.fails = 0
		ae.lockedUntil = now.Add(d)
		logger.Warn("登录防护：IP %s 对账号 %q 连续输错 %d 次，冷却 %s", guardIP(ip), username, guardAccountMaxFails, humanDuration(d))
		return newLockedError(d, "密码错误次数过多")
	}
	return fmt.Errorf("用户名或密码错误（还可尝试 %d 次，之后需等待 %s）",
		guardAccountMaxFails-ae.fails, humanDuration(g.nextAccountLock(ae, now)))
}

// Success 登录成功：清除该 IP + 账号的失败记录（IP 维度的累计不清，避免用一个有效账号刷新计数）。
func (g *LoginGuard) Success(ip, username string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.entries, guardAccountKey(ip, username))
}

// nextAccountLock 该账号下一次触发冷却时的时长。
func (g *LoginGuard) nextAccountLock(e *guardEntry, now time.Time) time.Duration {
	level := e.lockLevel
	if now.Sub(e.lastLock) > guardEscalateReset {
		level = 0
		e.lockLevel = 0
	}
	if level >= len(guardAccountLocks) {
		level = len(guardAccountLocks) - 1
	}
	return guardAccountLocks[level]
}

// entry 取出（或新建）计数项；距上次失败超过计数窗口的，失败次数清零。
func (g *LoginGuard) entry(key string, now time.Time) *guardEntry {
	e := g.entries[key]
	if e == nil {
		e = &guardEntry{}
		g.entries[key] = e
	}
	if now.Sub(e.lastFail) > guardFailWindow {
		e.fails = 0
	}
	return e
}

// sweep 定期清理已无意义的计数项，避免内存随不同 IP/用户名无限增长。
func (g *LoginGuard) sweep(now time.Time) {
	if now.Sub(g.lastSweep) < guardSweepEvery {
		return
	}
	g.lastSweep = now
	for k, e := range g.entries {
		if now.After(e.lockedUntil) && now.Sub(e.lastFail) > guardFailWindow && now.Sub(e.lastLock) > guardEscalateReset {
			delete(g.entries, k)
		}
	}
}
