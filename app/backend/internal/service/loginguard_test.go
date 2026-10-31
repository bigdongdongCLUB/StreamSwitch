package service

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }
func newTestGuard() (*LoginGuard, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)}
	g := NewLoginGuard()
	g.now = c.now
	return g, c
}

func lockedFor(t *testing.T, err error) time.Duration {
	t.Helper()
	var le *LoginLockedError
	if !errors.As(err, &le) {
		t.Fatalf("期望冷却错误，得到 %v", err)
	}
	return le.RetryAfter
}

// failN 连续失败 n-1 次（都应是普通错误），返回第 n 次的结果
func failN(t *testing.T, g *LoginGuard, ip, user string, n int) error {
	t.Helper()
	for i := 1; i < n; i++ {
		err := g.Fail(ip, user)
		var le *LoginLockedError
		if errors.As(err, &le) {
			t.Fatalf("第 %d 次失败就进入了冷却", i)
		}
	}
	return g.Fail(ip, user)
}

func TestLoginGuardFiveFailsLocksOneMinute(t *testing.T) {
	g, c := newTestGuard()
	ip, user := "1.2.3.4", "admin"
	err := g.Fail(ip, user)
	if !strings.Contains(err.Error(), "还可尝试 4 次") || !strings.Contains(err.Error(), "1 分钟") {
		t.Fatalf("第 1 次失败提示不对: %v", err)
	}
	for i := 2; i <= 4; i++ {
		g.Fail(ip, user)
	}
	if d := lockedFor(t, g.Fail(ip, user)); d != time.Minute {
		t.Fatalf("第 5 次失败应冷却 1 分钟，实际 %s", d)
	}
	// 冷却期内：Check 直接拒绝（即使密码正确也不会走到校验）
	c.add(30 * time.Second)
	err = g.Check(ip, user)
	if d := lockedFor(t, err); d != 30*time.Second {
		t.Fatalf("剩余冷却应为 30 秒，实际 %s", d)
	}
	if !strings.Contains(err.Error(), "30 秒") {
		t.Fatalf("冷却提示不对: %v", err)
	}
	c.add(31 * time.Second)
	if err := g.Check(ip, user); err != nil {
		t.Fatalf("冷却结束后应可登录: %v", err)
	}
}

func TestLoginGuardEscalatesAndCaps(t *testing.T) {
	g, c := newTestGuard()
	ip, user := "1.2.3.4", "admin"
	want := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, w := range want {
		if d := lockedFor(t, failN(t, g, ip, user, 5)); d != w {
			t.Fatalf("第 %d 轮冷却应为 %s，实际 %s", i+1, w, d)
		}
		c.add(w + time.Second)
	}
	// 1 小时内没有再触发冷却 → 恢复为 1 分钟
	c.add(61 * time.Minute)
	if d := lockedFor(t, failN(t, g, ip, user, 5)); d != time.Minute {
		t.Fatalf("超过 1 小时后应恢复为 1 分钟，实际 %s", d)
	}
}

func TestLoginGuardSuccessResets(t *testing.T) {
	g, c := newTestGuard()
	ip, user := "1.2.3.4", "admin"
	lockedFor(t, failN(t, g, ip, user, 5))
	c.add(61 * time.Second)
	for i := 0; i < 4; i++ {
		g.Fail(ip, user)
	}
	g.Success(ip, user)
	// 成功后失败次数与升级档位都清零
	if d := lockedFor(t, failN(t, g, ip, user, 5)); d != time.Minute {
		t.Fatalf("登录成功后冷却应回到 1 分钟，实际 %s", d)
	}
}

func TestLoginGuardPerIPAndAccount(t *testing.T) {
	g, _ := newTestGuard()
	lockedFor(t, failN(t, g, "1.2.3.4", "Admin", 5))
	// 用户名不区分大小写
	lockedFor(t, g.Check("1.2.3.4", " admin "))
	// 其他 IP 上的同一账号不受影响（外网乱试不会把管理员锁在门外）
	if err := g.Check("5.6.7.8", "admin"); err != nil {
		t.Fatalf("其他 IP 不应被冷却: %v", err)
	}
	// 同一 IP 的其他账号也不受账号冷却影响
	if err := g.Check("1.2.3.4", "other"); err != nil {
		t.Fatalf("同 IP 其他账号不应被冷却: %v", err)
	}
}

func TestLoginGuardIPLimitAcrossUsernames(t *testing.T) {
	g, c := newTestGuard()
	ip := "9.9.9.9"
	for i := 0; i < guardIPMaxFails-1; i++ {
		err := g.Fail(ip, "user"+string(rune('a'+i)))
		var le *LoginLockedError
		if errors.As(err, &le) {
			t.Fatalf("第 %d 次就触发了 IP 冷却", i+1)
		}
	}
	err := g.Fail(ip, "another")
	if d := lockedFor(t, err); d != guardIPLock {
		t.Fatalf("IP 冷却应为 %s，实际 %s", guardIPLock, d)
	}
	if !strings.Contains(err.Error(), "该 IP") {
		t.Fatalf("IP 冷却提示不对: %v", err)
	}
	if err := g.Check(ip, "brand-new"); err == nil {
		t.Fatal("IP 冷却期间任何账号都应被拒绝")
	}
	if err := g.Check("8.8.8.8", "brand-new"); err != nil {
		t.Fatalf("其他 IP 不应受影响: %v", err)
	}
	c.add(guardIPLock + time.Second)
	if err := g.Check(ip, "brand-new"); err != nil {
		t.Fatalf("IP 冷却结束后应可登录: %v", err)
	}
}

func TestLoginGuardFailWindowExpires(t *testing.T) {
	g, c := newTestGuard()
	ip, user := "1.2.3.4", "admin"
	for i := 0; i < 4; i++ {
		g.Fail(ip, user)
	}
	c.add(guardFailWindow + time.Second)
	if err := g.Fail(ip, user); !strings.Contains(err.Error(), "还可尝试 4 次") {
		t.Fatalf("超过计数窗口后应重新计数: %v", err)
	}
}

func TestLoginGuardSweep(t *testing.T) {
	g, c := newTestGuard()
	for i := 0; i < 50; i++ {
		g.Fail("10.0.0.1", "u"+string(rune('A'+i)))
	}
	c.add(2 * time.Hour)
	g.Fail("10.0.0.2", "x") // 触发清理
	if n := len(g.entries); n != 2 {
		t.Fatalf("过期记录应被清理，剩余 %d 条", n)
	}
}

func TestHumanDuration(t *testing.T) {
	cases := map[time.Duration]string{
		time.Second: "1 秒", 59 * time.Second: "59 秒", time.Minute: "1 分钟",
		90 * time.Second: "1 分 30 秒", 15 * time.Minute: "15 分钟", 1500 * time.Millisecond: "2 秒",
	}
	for d, want := range cases {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%s) = %q，期望 %q", d, got, want)
		}
	}
}
