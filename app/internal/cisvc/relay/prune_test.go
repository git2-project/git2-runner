package relay

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunEveryWaitsFirstThenRepeatsUntilCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		runEvery(ctx, 20*time.Millisecond, time.Millisecond, func(context.Context) {
			if calls.Add(1) == 3 {
				cancel()
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runEvery did not stop when its context ended")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("f ran %d times, want 3", got)
	}
}

func TestRunEveryDoesNothingBeforeTheFirstWait(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	ran := false
	runEvery(ctx, time.Hour, time.Hour, func(context.Context) { ran = true })
	if ran {
		t.Error("f ran before the first wait ended")
	}
}
