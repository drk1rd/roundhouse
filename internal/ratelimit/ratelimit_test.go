package ratelimit

import (
	"sync"
	"testing"
	"time"
)

func newAt(t0 time.Time) (*Memory, *time.Time) {
	now := t0
	m := NewMemory()
	m.now = func() time.Time { return now }
	return m, &now
}

func TestRPM(t *testing.T) {
	m, now := newAt(time.Unix(1_000_000, 0))
	for i := range 60 {
		if d := m.Admit("k", 60, 0, 0); !d.OK || d.RemainingRequests != 59-i {
			t.Fatalf("request %d refused: %+v", i, d)
		}
	}
	d := m.Admit("k", 60, 0, 0)
	if d.OK || d.Reason != "rpm" || d.RetryAfter != time.Second {
		t.Fatalf("61st request: %+v", d)
	}
	*now = now.Add(time.Second)
	if !m.Admit("k", 60, 0, 0).OK {
		t.Fatal("one request should be back after 1s")
	}
	if !m.Admit("other", 60, 0, 0).OK {
		t.Fatal("limits must be per key")
	}
}

func TestTPMDebtAndSettle(t *testing.T) {
	m, now := newAt(time.Unix(2_000_000, 0))
	// 1000 TPM; estimate 100, actual 1500: the key goes into debt.
	if !m.Admit("k", 0, 1000, 100).OK {
		t.Fatal("first request refused")
	}
	m.Settle("k", 1000, 1400)
	d := m.Admit("k", 0, 1000, 100)
	if d.OK || d.Reason != "tpm" {
		t.Fatalf("should be refused while in debt: %+v", d)
	}
	// Debt is 500 tokens; refill is 1000/min, so ~30s to get back above 0.
	if d.RetryAfter < 29*time.Second || d.RetryAfter > 31*time.Second {
		t.Fatalf("retry after %v", d.RetryAfter)
	}
	*now = now.Add(31 * time.Second)
	if !m.Admit("k", 0, 1000, 100).OK {
		t.Fatal("should recover after refill")
	}
	// A failed request (0 tokens) refunds its estimate.
	m.Settle("k", 1000, -100)
}

func TestLimitChangeTakesEffect(t *testing.T) {
	m, _ := newAt(time.Unix(3_000_000, 0))
	for range 5 {
		m.Admit("k", 100, 0, 0)
	}
	// Lowered to 3/min: the bucket shrinks to the new limit.
	for i := range 3 {
		if !m.Admit("k", 3, 0, 0).OK {
			t.Fatalf("request %d under new limit refused", i)
		}
	}
	if m.Admit("k", 3, 0, 0).OK {
		t.Fatal("new lower limit not applied")
	}
	if d := m.Admit("k", 0, 0, 0); !d.OK || d.RemainingRequests != -1 {
		t.Fatal("limit 0 means unlimited")
	}
}

func TestConcurrentAdmitIsExact(t *testing.T) {
	m, _ := newAt(time.Unix(4_000_000, 0))
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 500 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if m.Admit("k", 100, 0, 0).OK {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 100 {
		t.Fatalf("admitted %d of 500 with a limit of 100", ok)
	}
}
