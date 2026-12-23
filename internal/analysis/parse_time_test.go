package analysis

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// On a busy computer the clock runs while the process waits. That isn't the parser's time.
func TestAParseIsTimedByTheProcessor(t *testing.T) {
	old := processTime
	defer func() { processTime = old }()
	var used atomic.Int64
	processTime = func() time.Duration { return time.Duration(used.Load()) }

	began := time.Now()
	ctx, cancel := parseTime()
	defer cancel()
	time.Sleep(2 * parseShare)
	if ctx.Err() != nil && time.Since(began) < parseWait {
		t.Fatalf("a parse that got no processor time was ended: %v", ctx.Err())
	}
	used.Store(int64(parseShare) * max(parsers.Load(), 1))
	<-ctx.Done()
	if ctx.Err() != context.Canceled && time.Since(began) < parseWait {
		t.Fatalf("a parse that had its share went on: %v", ctx.Err())
	}
}
