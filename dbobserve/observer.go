// Package dbobserve provides caller-owned, bounded database operation telemetry
// without a driver or provider dependency.
package dbobserve

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// QueryStage describes the actual observation boundary, not a server-side SQL
// execution or business outcome. QueryOpen ends when database/sql returns Rows;
// QueryComplete is explicitly finished by a caller after consuming/closing rows.
type QueryStage uint8

const (
	QueryExec QueryStage = iota
	QueryOpen
	QueryComplete
	queryStageCount
)

// QueryOutcome describes only the observed API operation.
type QueryOutcome uint8

const (
	QueryOK QueryOutcome = iota
	QueryError
	QueryCanceled
	QueryDeadline
	QueryNoRows
	queryOutcomeCount
)

const (
	maxQueryOperations = 64
	maxQueryEvents     = 128
)

var (
	errQueryObserverBounds = errors.New("invalid query observer bounds")
	errQueryObserverScope  = errors.New("invalid query observer scope")
)

// QueryStats contains invocation counts and bounded latency aggregates. Buckets
// are exclusive: <=1ms, <=5ms, <=10ms, <=50ms, <=100ms, <=500ms, <=1s, >1s.
// Counters and summed nanoseconds saturate rather than wrap.
type QueryStats struct {
	Count            uint64
	TotalNanoseconds uint64
	MaxNanoseconds   uint64
	Buckets          [8]uint64
}

// QueryObservation has only an ordinal within its observer, a caller-defined
// numeric operation slot, a closed stage/outcome, and elapsed time.
type QueryObservation struct {
	Sequence  uint64
	Operation uint8
	Stage     QueryStage
	Outcome   QueryOutcome
	Duration  time.Duration
}

// QuerySnapshot is a copy. A missing completion or a discarded event is not
// success or proof of an exhaustive query census. Stats are not event-sampled.
type QuerySnapshot struct {
	Started, Completed, EventsDropped uint64
	Stats                             [][queryStageCount][queryOutcomeCount]QueryStats
	Events                            []QueryObservation
}

// QueryObserver is an opt-in, caller-owned bounded recorder. Do not copy it.
// Operation slots are defined by trusted application code, never request IDs
// or SQL text; a caller can use separate observers for locally scoped profiling.
// No sink callbacks, database operations, I/O, or context retention occur here.
type QueryObserver struct {
	mu                          sync.Mutex
	started, completed, dropped uint64
	stats                       [][queryStageCount][queryOutcomeCount]QueryStats
	events                      []QueryObservation
	eventLimit                  int
}

// NewQueryObserver allocates fixed-size statistics and optional event storage.
func NewQueryObserver(operationSlots, eventLimit int) (*QueryObserver, error) {
	if operationSlots < 1 || operationSlots > maxQueryOperations || eventLimit < 0 || eventLimit > maxQueryEvents {
		return nil, errQueryObserverBounds
	}
	return &QueryObserver{
		stats:      make([][queryStageCount][queryOutcomeCount]QueryStats, operationSlots),
		events:     make([]QueryObservation, 0, eventLimit),
		eventLimit: eventLimit,
	}, nil
}

type queryObserverKey struct{}
type queryObserverScope struct {
	observer  *QueryObserver
	operation uint8
}

// WithQueryObserver adds the caller's registered operation slot to a context.
// It does not change cancellation, deadlines, or execution authority. Invalid
// slots are configuration errors, not database errors. A nil observer disables
// observation for this derived scope.
func WithQueryObserver(ctx context.Context, observer *QueryObserver, operation uint8) (context.Context, error) {
	if ctx == nil || (observer != nil && int(operation) >= len(observer.stats)) {
		return nil, errQueryObserverScope
	}
	return context.WithValue(ctx, queryObserverKey{}, queryObserverScope{observer, operation}), nil
}

// BeginQueryObservation returns nil if disabled. Finish once with the actual
// operation error, including errors from Scan/Rows.Err/Close when observing the
// complete query. The returned closure is idempotent; it does not retain ctx.
// Do not wrap the same observation boundary twice (service ExecContext and
// QueryContext already report their respective Exec and Open stages).
func BeginQueryObservation(ctx context.Context, stage QueryStage) func(error) {
	if ctx == nil || stage >= queryStageCount {
		return nil
	}
	scope, _ := ctx.Value(queryObserverKey{}).(queryObserverScope)
	o := scope.observer
	if o == nil {
		return nil
	}
	start := time.Now()
	o.mu.Lock()
	o.started = saturatingQueryAdd(o.started, 1)
	sequence := o.started
	o.mu.Unlock()
	var once sync.Once
	return func(err error) {
		once.Do(func() {
			o.finish(QueryObservation{sequence, scope.operation, stage, classifyQueryOutcome(err), time.Since(start)})
		})
	}
}

func classifyQueryOutcome(err error) QueryOutcome {
	switch {
	case err == nil:
		return QueryOK
	case errors.Is(err, context.DeadlineExceeded):
		return QueryDeadline
	case errors.Is(err, context.Canceled):
		return QueryCanceled
	case errors.Is(err, sql.ErrNoRows):
		return QueryNoRows
	default:
		return QueryError
	}
}

func (o *QueryObserver) finish(event QueryObservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.completed = saturatingQueryAdd(o.completed, 1)
	stats := &o.stats[event.Operation][event.Stage][event.Outcome]
	// Only convert a nonnegative signed duration. Clamp at the common
	// recording boundary so the sample, totals and histogram agree.
	var nanos uint64
	if elapsed := event.Duration; elapsed >= 0 {
		nanos = uint64(elapsed)
	} else {
		event.Duration = 0
	}
	stats.Count = saturatingQueryAdd(stats.Count, 1)
	stats.TotalNanoseconds = saturatingQueryAdd(stats.TotalNanoseconds, nanos)
	stats.MaxNanoseconds = max(stats.MaxNanoseconds, nanos)
	bucket := 7
	for i, limit := range [...]time.Duration{time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 500 * time.Millisecond, time.Second} {
		if event.Duration <= limit {
			bucket = i
			break
		}
	}
	stats.Buckets[bucket] = saturatingQueryAdd(stats.Buckets[bucket], 1)
	if len(o.events) < o.eventLimit {
		o.events = append(o.events, event)
	} else {
		o.dropped = saturatingQueryAdd(o.dropped, 1)
	}
}

func saturatingQueryAdd(a, b uint64) uint64 {
	if ^uint64(0)-a < b {
		return ^uint64(0)
	}
	return a + b
}

// Snapshot copies statistics and retained events without sealing the observer.
func (o *QueryObserver) Snapshot() QuerySnapshot {
	if o == nil {
		return QuerySnapshot{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return QuerySnapshot{
		Started:       o.started,
		Completed:     o.completed,
		EventsDropped: o.dropped,
		Stats:         append([][queryStageCount][queryOutcomeCount]QueryStats(nil), o.stats...),
		Events:        append([]QueryObservation(nil), o.events...),
	}
}
