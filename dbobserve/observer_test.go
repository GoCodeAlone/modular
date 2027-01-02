package dbobserve

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestQueryObserverBoundsConcurrentAndDetachedSnapshot(t *testing.T) {
	for _, size := range [][2]int{{0, 0}, {65, 0}, {1, -1}, {1, 129}} {
		if observer, err := NewQueryObserver(size[0], size[1]); observer != nil || err == nil {
			t.Fatal("invalid observer bounds accepted")
		}
	}
	o, err := NewQueryObserver(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WithQueryObserver(t.Context(), o, 1); err == nil {
		t.Fatal("unregistered operation accepted")
	}
	if BeginQueryObservation(t.Context(), QueryExec) != nil {
		t.Fatal("disabled observation unexpectedly active")
	}
	ctx, err := WithQueryObserver(t.Context(), o, 0)
	if err != nil {
		t.Fatal(err)
	}
	if BeginQueryObservation(ctx, QueryStage(255)) != nil {
		t.Fatal("unregistered stage accepted")
	}
	pending := BeginQueryObservation(ctx, QueryExec)
	const count = 32
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			finish := BeginQueryObservation(ctx, QueryExec)
			finish(errors.New("private-error-canary"))
			finish(nil)
		}()
	}
	wg.Wait()
	got := o.Snapshot()
	stats := got.Stats[0][QueryExec][QueryError]
	var bucketCount uint64
	for _, count := range stats.Buckets {
		bucketCount += count
	}
	if got.Started != count+1 || got.Completed != count || got.EventsDropped != count-2 || len(got.Events) != 2 ||
		stats.Count != count || bucketCount != count || stats.TotalNanoseconds < stats.MaxNanoseconds {
		t.Fatal("bounded concurrent observations or counts incorrect")
	}
	got.Stats[0][QueryExec][QueryError].Count = 0
	got.Events[0].Sequence = 0
	pending(nil)
	again := o.Snapshot()
	if again.Stats[0][QueryExec][QueryError].Count != count || again.Events[0].Sequence == 0 || again.Completed != count+1 {
		t.Fatal("snapshot mutable or completion not retained")
	}
	if saturatingQueryAdd(^uint64(0)-1, 2) != ^uint64(0) {
		t.Fatal("counter wrapped")
	}
}

func TestQueryObserverClosedOutcomesAndScope(t *testing.T) {
	o, err := NewQueryObserver(2, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := WithQueryObserver(t.Context(), o, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, err := WithQueryObserver(ctx, o, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ctx   context.Context
		stage QueryStage
		err   error
	}{
		{ctx, QueryExec, nil},
		{ctx, QueryExec, errors.New("private-error-canary")},
		{ctx, QueryExec, context.Canceled},
		{ctx, QueryExec, context.DeadlineExceeded},
		{ctx2, QueryComplete, sql.ErrNoRows},
	} {
		finish := BeginQueryObservation(tc.ctx, tc.stage)
		if finish == nil {
			t.Fatal("expected enabled recorder")
		}
		finish(tc.err)
	}
	disabled, err := WithQueryObserver(ctx2, nil, 0)
	if err != nil || BeginQueryObservation(disabled, QueryExec) != nil {
		t.Fatal("nil observer did not disable inherited observation")
	}
	got := o.Snapshot()
	if got.Started != 5 || got.Completed != 5 || got.EventsDropped != 5 || len(got.Events) != 0 {
		t.Fatal("stats-only observer coverage mismatch")
	}
	if got.Stats[0][QueryExec][QueryOK].Count != 1 ||
		got.Stats[0][QueryExec][QueryError].Count != 1 ||
		got.Stats[0][QueryExec][QueryCanceled].Count != 1 ||
		got.Stats[0][QueryExec][QueryDeadline].Count != 1 ||
		got.Stats[1][QueryComplete][QueryNoRows].Count != 1 {
		t.Fatal("closed outcome attribution mismatch")
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "private-error") {
		t.Fatal("observer disclosed raw error")
	}
}

func TestQueryObserverContextAuthorityUnchanged(t *testing.T) {
	type privateKey struct{}
	parent, cancel := context.WithTimeout(context.WithValue(t.Context(), privateKey{}, "private-value"), time.Minute)
	defer cancel()
	o, err := NewQueryObserver(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := WithQueryObserver(parent, o, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantDeadline, wantOK := parent.Deadline()
	gotDeadline, gotOK := ctx.Deadline()
	if !wantOK || !gotOK || !gotDeadline.Equal(wantDeadline) || ctx.Value(privateKey{}) != "private-value" {
		t.Fatal("observer scope altered existing context")
	}
	finish := BeginQueryObservation(ctx, QueryExec)
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("observer scope lost caller cancellation")
	}
	finish(ctx.Err())
	got := o.Snapshot()
	if got.Completed != 1 || got.Stats[0][QueryExec][QueryCanceled].Count != 1 {
		t.Fatal("canceled observation not recorded")
	}
}

func BenchmarkQueryObserverDisabled(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if BeginQueryObservation(ctx, QueryExec) != nil {
			b.Fatal("unexpected observer")
		}
	}
}

func TestQueryObserverSignedDurationBounds(t *testing.T) {
	o, err := NewQueryObserver(1, 3)
	if err != nil {
		t.Fatal(err)
	}
	const maximum = time.Duration(1<<63 - 1)
	var sequence uint64
	for _, elapsed := range []time.Duration{-1, maximum, maximum} {
		sequence++
		o.finish(QueryObservation{Sequence: sequence, Stage: QueryExec, Outcome: QueryOK, Duration: elapsed})
	}
	got := o.Snapshot()
	stats := got.Stats[0][QueryExec][QueryOK]
	if len(got.Events) != 3 || got.Events[0].Duration != 0 || got.Events[1].Duration != maximum || got.Events[2].Duration != maximum ||
		stats.Count != 3 || stats.TotalNanoseconds != uint64(maximum)*2 || stats.MaxNanoseconds != uint64(maximum) ||
		stats.Buckets[0] != 1 || stats.Buckets[7] != 2 {
		t.Fatal("signed duration bounds corrupted retained event or latency totals")
	}
}
