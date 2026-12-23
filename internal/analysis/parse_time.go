package analysis

import (
	"context"
	"sync/atomic"
	"syscall"
	"time"
)

// A parse may use parseShare of the processor, and wait parseWait for it at most.
const (
	parseShare = 350 * time.Millisecond
	parseWait  = 4 * time.Second
)

// The parsers at work, also one that nobody waits for any more.
var parsers atomic.Int64

// processTime is the processor time that this process has had.
var processTime = func() time.Duration {
	var used syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &used) != nil {
		return 0
	}
	return time.Duration(used.Utime.Nano() + used.Stime.Nano())
}

// parseTime ends a parse that has had its share of the processor, not one that is waiting for it. By the clock alone, a
// busy computer finds an ordinary file too hard to read, and the page says something else about it the next time.
func parseTime() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), parseWait)
	start := processTime()
	go func() {
		for left := parseShare; left > 0; left = parseShare - (processTime()-start)/time.Duration(max(parsers.Load(), 1)) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(max(left, 10*time.Millisecond)):
			}
		}
		cancel()
	}()
	return ctx, cancel
}
