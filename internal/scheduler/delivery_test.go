package scheduler

import (
	"context"
	"testing"
	"time"
)

func TestDeliveryLimiterScalesUpWithGainAndCapsAtServerIO(t *testing.T) {
	dl := newDeliveryLimiter()
	now := time.Now()
	maxIO := 3

	// Simulate queued deliveries waiting while releasing at conc=1 (20 MB/s).
	dl.mu.Lock()
	dl.waiting = 1
	dl.mu.Unlock()
	dl.Release(1, 20*1024*1024, time.Second, 5.0, maxIO, now)
	if got := dl.Target(maxIO); got != 2 {
		t.Fatalf("expected delivery target to scale to 2 when waiter present and iowait=5%%, got %d", got)
	}

	// Simulate conc=2 achieving 38 MB/s total (> 20 * 1.05) -> scales up to 3 (maxIO).
	t2 := now.Add(autoScaleUpCooldown + time.Second)
	dl.mu.Lock()
	dl.waiting = 1
	dl.mu.Unlock()
	dl.Release(2, 19*1024*1024, time.Second, 8.0, maxIO, t2)
	if got := dl.Target(maxIO); got != 3 {
		t.Fatalf("expected delivery target to scale to 3 (maxIO=3) with 38 MB/s aggregate, got %d", got)
	}

	// Verify Acquire respects Target and cancels cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i := 0; i < 3; i++ {
		if _, ok := dl.Acquire(ctx, func() int { return maxIO }); !ok {
			t.Fatalf("expected acquire #%d to succeed", i+1)
		}
	}
}

func TestDeliveryLimiterBacksOffOnKneeAndIOWait(t *testing.T) {
	dl := newDeliveryLimiter()
	now := time.Now()
	maxIO := 4

	dl.mu.Lock()
	dl.waiting = 1
	dl.mu.Unlock()
	dl.Release(1, 50*1024*1024, time.Second, 2.0, maxIO, now)
	if got := dl.Target(maxIO); got != 2 {
		t.Fatalf("expected initial scale to 2, got %d", got)
	}

	// Conc=2 produces 40 MB/s total (< 50 * 1.05): knee detection backs off to 1.
	t2 := now.Add(autoScaleDownCooldown + time.Second)
	dl.Release(2, 20*1024*1024, time.Second, 10.0, maxIO, t2)
	if got := dl.Target(maxIO); got != 1 {
		t.Fatalf("expected knee detection to back off target to 1, got %d", got)
	}

	// Even if target was 2, high IO wait (>= 25%) forces scale down.
	dl.mu.Lock()
	dl.target = 2
	dl.learnedCap = 0
	dl.mu.Unlock()
	t3 := t2.Add(autoScaleDownCooldown + time.Second)
	dl.Release(2, 60*1024*1024, time.Second, 30.0, maxIO, t3)
	if got := dl.Target(maxIO); got != 1 {
		t.Fatalf("expected iowait=30%% to back off target to 1, got %d", got)
	}
}

func TestDeliveryLimiterProbesConc2WhenSecondWaiterArrives(t *testing.T) {
	dl := newDeliveryLimiter()
	maxIO := 10
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	c1, ok1 := dl.Acquire(ctx, func() int { return maxIO })
	if !ok1 || c1 != 1 {
		t.Fatalf("expected first acquire conc=1, got %d ok=%v", c1, ok1)
	}
	c2, ok2 := dl.Acquire(ctx, func() int { return maxIO })
	if !ok2 || c2 != 2 {
		t.Fatalf("expected second concurrent acquire to probe conc=2 immediately when maxIO=10, got %d ok=%v", c2, ok2)
	}
}
