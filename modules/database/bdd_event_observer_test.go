package database

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	cloudevents "github.com/cloudevents/sdk-go/v2"
)

// TestEventObserver captures events for BDD testing
type TestEventObserver struct {
	mu      sync.RWMutex
	events  []cloudevents.Event
	id      string
	changed chan struct{}
}

func newTestEventObserver() *TestEventObserver {
	return &TestEventObserver{
		id:      "test-observer-database",
		changed: make(chan struct{}),
	}
}

func (o *TestEventObserver) OnEvent(ctx context.Context, event cloudevents.Event) error {
	clone := event.Clone()
	o.mu.Lock()
	o.events = append(o.events, clone)
	close(o.changed)
	o.changed = make(chan struct{})
	o.mu.Unlock()
	return nil
}

func (o *TestEventObserver) ObserverID() string {
	return o.id
}

func (o *TestEventObserver) GetEvents() []cloudevents.Event {
	o.mu.RLock()
	defer o.mu.RUnlock()
	events := make([]cloudevents.Event, len(o.events))
	copy(events, o.events)
	return events
}

func (o *TestEventObserver) Reset() {
	o.mu.Lock()
	o.events = nil
	close(o.changed)
	o.changed = make(chan struct{})
	o.mu.Unlock()
}

type migrationEventReceipt struct {
	MigrationID string `json:"migration_id"`
	Version     string `json:"version"`
	Error       string `json:"error"`
}

// Observe the event and capture the next-change channel under the same lock.
// A delivery before, during, or after the snapshot cannot lose a wakeup.
// Ignore unrelated events; caller supplies the bounded context.
func (o *TestEventObserver) waitForMigrationReceipt(ctx context.Context, eventType, migrationID string) (migrationEventReceipt, error) {
	for {
		if err := ctx.Err(); err != nil {
			return migrationEventReceipt{}, fmt.Errorf("migration %q event %q not observed: %w", migrationID, eventType, err)
		}
		o.mu.RLock()
		types := make([]string, 0, len(o.events))
		for _, event := range o.events {
			types = append(types, event.Type())
			if event.Type() != eventType {
				continue
			}
			var receipt migrationEventReceipt
			if err := event.DataAs(&receipt); err == nil && receipt.MigrationID == migrationID {
				o.mu.RUnlock()
				return receipt, nil
			}
		}
		changed := o.changed
		o.mu.RUnlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return migrationEventReceipt{}, fmt.Errorf("migration %q event %q not observed (captured %v): %w", migrationID, eventType, types, ctx.Err())
		}
	}
}

// A test-only context observes when the waiter has completed its initial
// snapshot and is actually waiting. No delay or scheduler guess is necessary.
type observerWaitingContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *observerWaitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func addSyntheticMigrationReceipt(t *testing.T, o *TestEventObserver, eventType, id, version, errorText string) {
	t.Helper()
	event := cloudevents.NewEvent()
	event.SetType(eventType)
	if err := event.SetData(cloudevents.ApplicationJSON, migrationEventReceipt{MigrationID: id, Version: version, Error: errorText}); err != nil {
		t.Fatal(err)
	}
	if err := o.OnEvent(t.Context(), event); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationReceiptWaitsForExactDelayedEvent(t *testing.T) {
	o := newTestEventObserver()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	observed := &observerWaitingContext{Context: ctx, waiting: make(chan struct{})}
	type result struct {
		receipt migrationEventReceipt
		err     error
	}
	done := make(chan result, 1)
	go func() {
		receipt, err := o.waitForMigrationReceipt(observed, "migration.failed", "wanted")
		done <- result{receipt, err}
	}()
	select {
	case <-observed.waiting:
	case <-ctx.Done():
		t.Fatal("observer never reached wait")
	}
	addSyntheticMigrationReceipt(t, o, "migration.failed", "other", "1.2.0", "unrelated")
	addSyntheticMigrationReceipt(t, o, "migration.started", "wanted", "1.2.0", "")
	addSyntheticMigrationReceipt(t, o, "migration.failed", "wanted", "1.2.0", "synthetic SQL failure")
	select {
	case got := <-done:
		if got.err != nil || got.receipt != (migrationEventReceipt{MigrationID: "wanted", Version: "1.2.0", Error: "synthetic SQL failure"}) {
			t.Fatalf("unexpected receipt %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("matching receipt not observed")
	}
}

func TestMigrationReceiptAlreadyPresentAndReset(t *testing.T) {
	o := newTestEventObserver()
	addSyntheticMigrationReceipt(t, o, "migration.completed", "wanted", "1.1.0", "")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := o.waitForMigrationReceipt(ctx, "migration.completed", "wanted")
	if err != nil || got.Version != "1.1.0" {
		t.Fatalf("existing receipt lost: %+v %v", got, err)
	}
	o.Reset()
	if events := o.GetEvents(); len(events) != 0 {
		t.Fatalf("reset retained %d events", len(events))
	}
	absent, stop := context.WithCancel(ctx)
	defer stop()
	observed := &observerWaitingContext{Context: absent, waiting: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := o.waitForMigrationReceipt(observed, "migration.completed", "wanted")
		done <- err
	}()
	select {
	case <-observed.waiting:
	case err := <-done:
		t.Fatalf("reset retained old receipt or failed before waiting: %v", err)
	case <-ctx.Done():
		t.Fatal("observer never reached wait after reset")
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected cancellation result: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("canceled observer wait did not return")
	}
}

type cyclicMigrationError struct{}

func (cyclicMigrationError) Error() string   { return "cycle" }
func (e cyclicMigrationError) Unwrap() error { return e }

func TestMigrationFailureReceiptRequiresExactCause(t *testing.T) {
	cause := errors.New("synthetic SQL failure")
	wrapped := fmt.Errorf("failed to execute migration wanted: %w", cause)
	double := fmt.Errorf("failed to run migration: %w", wrapped)
	triple := fmt.Errorf("failed to run migration: %w", double)
	deep := error(cause)
	for i := 0; i < 9; i++ {
		deep = fmt.Errorf("wrapper: %w", deep)
	}
	for _, tc := range []struct {
		name    string
		receipt string
		err     error
		valid   bool
	}{
		{"single wrapper", cause.Error(), wrapped, true},
		{"concrete service double wrapper", cause.Error(), double, true},
		{"registered service triple wrapper", cause.Error(), triple, true},
		{"partial cause", "SQL failure", triple, false},
		{"intermediate cause", wrapped.Error(), triple, false},
		{"service wrapper", double.Error(), triple, false},
		{"outer error", triple.Error(), triple, false},
		{"missing receipt", "", triple, false},
		{"unwrapped error", cause.Error(), cause, false},
		{"missing error", cause.Error(), nil, false},
		{"joined causes", cause.Error(), fmt.Errorf("wrapped: %w", errors.Join(cause, errors.New("other"))), false},
		{"single joined cause", cause.Error(), fmt.Errorf("wrapped: %w", errors.Join(cause)), false},
		{"depth overflow", cause.Error(), deep, false},
		{"cycle", "cycle", cyclicMigrationError{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateMigrationFailureReceipt(migrationEventReceipt{Error: tc.receipt}, tc.err)
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}
