package scheduler

import (
	"context"
	"sync"
	"time"
)

// deliveryLimiter adaptively scales concurrent Server-to-Library disk writes
// between 1 and maxIO (configured Server I/O workers) based on aggregate MB/s
// write throughput and host I/O wait percentage.
type deliveryLimiter struct {
	mu            sync.Mutex
	notify        chan struct{}
	active        int
	waiting       int
	target        int
	mbpsEMA       map[int]float64
	learnedCap    int
	learnedAt     time.Time
	lastScaleUp   time.Time
	lastScaleDown time.Time
}

func newDeliveryLimiter() *deliveryLimiter {
	return &deliveryLimiter{
		notify:  make(chan struct{}),
		target:  1,
		mbpsEMA: make(map[int]float64),
	}
}

func (d *deliveryLimiter) broadcastLocked() {
	close(d.notify)
	d.notify = make(chan struct{})
}

// Target returns the current adaptive server-to-library write concurrency clamped to [1, max(1, maxIO)].
func (d *deliveryLimiter) Target(maxIO int) int {
	if maxIO < 1 {
		maxIO = 1
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.target < 1 {
		d.target = 1
	}
	if d.target > maxIO {
		return maxIO
	}
	return d.target
}

// Acquire blocks until an active delivery slot is available (up to maxIO) or ctx is canceled.
// Returns the concurrency level observed when the slot was acquired.
func (d *deliveryLimiter) Acquire(ctx context.Context, getMaxIO func() int) (int, bool) {
	d.mu.Lock()
	d.waiting++
	for {
		maxIO := 1
		if getMaxIO != nil {
			if m := getMaxIO(); m > 1 {
				maxIO = m
			}
		}
		limit := d.target
		if limit < 1 {
			limit = 1
		}
		if limit > maxIO {
			limit = maxIO
		}
		// If multiple files are waiting on Server and we haven't measured any saturation cap yet,
		// allow probing conc=2 immediately (or scaling up after cooldown while waiting) so a
		// single large transfer doesn't block a second concurrent write from even being tested.
		effectiveCap := maxIO
		now := time.Now()
		if d.learnedCap > 0 && now.Sub(d.learnedAt) < burnReprobeTTL && d.learnedCap < effectiveCap {
			effectiveCap = d.learnedCap
		}
		if d.active >= limit && limit < effectiveCap {
			if limit == 1 && d.learnedCap == 0 && len(d.mbpsEMA) == 0 {
				d.target = 2
				d.lastScaleUp = now
				limit = 2
			} else if !d.lastScaleUp.IsZero() && now.Sub(d.lastScaleUp) >= autoScaleUpCooldown && d.learnedCap == 0 {
				d.target++
				d.lastScaleUp = now
				limit = d.target
			}
		}
		if d.active < limit {
			d.waiting--
			d.active++
			conc := d.active
			d.mu.Unlock()
			return conc, true
		}
		ch := d.notify
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			d.mu.Lock()
			if d.waiting > 0 {
				d.waiting--
			}
			d.mu.Unlock()
			return 0, false
		case <-ch:
			d.mu.Lock()
		}
	}
}

// Release frees a delivery slot and records write throughput (bytesWritten over elapsed)
// along with host ioWaitPct to adaptively tune future concurrency up to maxIO.
func (d *deliveryLimiter) Release(concAtStart int, bytesWritten int64, elapsed time.Duration, ioWaitPct float64, maxIO int, now time.Time) {
	if maxIO < 1 {
		maxIO = 1
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	hadWaiters := d.waiting > 0 || d.active >= d.target
	if d.active > 0 {
		d.active--
	}

	// Estimate aggregate MB/s at this concurrency level.
	if bytesWritten > 0 && elapsed > 0 {
		perStreamMBps := (float64(bytesWritten) / (1024 * 1024)) / elapsed.Seconds()
		aggMBps := perStreamMBps * float64(max(1, concAtStart))
		prev := d.mbpsEMA[concAtStart]
		if prev <= 0 {
			d.mbpsEMA[concAtStart] = aggMBps
		} else {
			d.mbpsEMA[concAtStart] = 0.35*aggMBps + 0.65*prev
		}
	}

	if d.learnedCap > 0 && now.Sub(d.learnedAt) >= burnReprobeTTL {
		oldCap := d.learnedCap
		d.learnedCap = 0
		for k := range d.mbpsEMA {
			if k > oldCap {
				delete(d.mbpsEMA, k)
			}
		}
	}

	if d.target > maxIO {
		d.target = maxIO
	}
	if d.target < 1 {
		d.target = 1
	}

	// Knee detection: require >=5% aggregate MB/s gain over (conc - 1) to keep higher write concurrency.
	if concAtStart >= 2 {
		curEMA := d.mbpsEMA[concAtStart]
		prevEMA := d.mbpsEMA[concAtStart-1]
		if curEMA > 0 && prevEMA > 0 && curEMA < prevEMA*1.05 {
			d.learnedCap = concAtStart - 1
			d.learnedAt = now
			if d.target > concAtStart-1 && (d.lastScaleDown.IsZero() || now.Sub(d.lastScaleDown) >= autoScaleDownCooldown) {
				d.target = concAtStart - 1
				d.lastScaleDown = now
			}
		}
	}

	effectiveCap := maxIO
	if d.learnedCap > 0 && now.Sub(d.learnedAt) < burnReprobeTTL && d.learnedCap < effectiveCap {
		effectiveCap = d.learnedCap
	}

	if ioWaitPct >= 25 {
		if d.target > 1 && (d.lastScaleDown.IsZero() || now.Sub(d.lastScaleDown) >= autoScaleDownCooldown) {
			d.target--
			d.lastScaleDown = now
		}
	} else if hadWaiters && d.target < effectiveCap {
		if d.lastScaleUp.IsZero() || now.Sub(d.lastScaleUp) >= autoScaleUpCooldown {
			d.target++
			d.lastScaleUp = now
		}
	}

	d.broadcastLocked()
}
