package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular/statetest"
)

type schedulerEvidence struct {
	Job           Job
	History       []JobExecution
	Calls         int
	Events        []string
	CallbackBound bool
}

type matrixEventSink struct {
	mu     sync.Mutex
	events []string
}

func (s *matrixEventSink) EmitEvent(_ context.Context, event cloudevents.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event.Type())
	return nil
}
func (s *matrixEventSink) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

func decodeSchedulerEvidence(snapshot statetest.Snapshot) (schedulerEvidence, error) {
	var v schedulerEvidence
	err := json.Unmarshal([]byte(snapshot.Evidence), &v)
	return v, err
}

var errSchedulerEvidence = errors.New("unexpected scheduler effect")

func schedulerEffect(event string, cas bool) func(statetest.Snapshot, statetest.Snapshot) error {
	return func(before, after statetest.Snapshot) error {
		b, err := decodeSchedulerEvidence(before)
		if err != nil {
			return err
		}
		a, err := decodeSchedulerEvidence(after)
		if err != nil {
			return err
		}
		if a.Job.Revision != b.Job.Revision+1 || a.Calls != b.Calls || !reflect.DeepEqual(a.History, b.History) || !a.CallbackBound || !b.CallbackBound {
			return errSchedulerEvidence
		}
		expected := b.Job
		expected.Revision = a.Job.Revision
		if !cas {
			if a.Job.UpdatedAt.IsZero() || a.Job.UpdatedAt.Before(b.Job.UpdatedAt) {
				return errSchedulerEvidence
			}
			expected.UpdatedAt = a.Job.UpdatedAt
		}
		expectedEvents := append([]string(nil), b.Events...)
		if !cas && event == "cancel" {
			expectedEvents = append(expectedEvents, EventTypeJobCancelled)
		}
		if !reflect.DeepEqual(expectedEvents, a.Events) {
			return errSchedulerEvidence
		}
		expected.Status = a.Job.Status
		if !cas && event == "rebind" {
			expected.AttemptID = ""
			expected.LastError = ""
		}
		if !reflect.DeepEqual(expected, a.Job) {
			return errSchedulerEvidence
		}
		return nil
	}
}

func schedulerStateAdapter() statetest.Adapter {
	return statetest.Adapter{Name: "scheduler public API + MemoryJobStore readback", Setup: func(state string) (statetest.Driver, error) {
		store := NewMemoryJobStore(time.Hour)
		sink := &matrixEventSink{}
		sch := NewScheduler(store, WithLogger(&mockLogger{}), WithEventEmitter(sink))
		calls := 0
		// Seed persisted lifecycle snapshots, including open history for running.
		// No live workers or clock-dependent execution.
		due := time.Date(2099, time.January, 1, 0, 0, 0, 0, time.UTC)
		old := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		job := Job{ID: "job", Name: "job", Status: JobStatus(state), RunAt: due, NextRun: &due, CreatedAt: old, UpdatedAt: old, JobFunc: func(context.Context) error { calls++; return nil }}
		history := JobExecution{JobID: "job", AttemptID: "previous", Status: "completed", StartTime: old, EndTime: old.Add(time.Second)}
		if err := store.AddJobExecution(history); err != nil {
			return statetest.Driver{}, err
		}
		if state == "running" {
			job.AttemptID = "open"
			if err := store.AddJobExecution(JobExecution{JobID: "job", AttemptID: "open", Status: "running", StartTime: old.Add(time.Minute)}); err != nil {
				return statetest.Driver{}, err
			}
		}
		if state == "failed" {
			job.AttemptID = "failed"
			job.LastError = "prior failure"
		}
		if err := store.AddJob(job); err != nil {
			return statetest.Driver{}, err
		}
		return statetest.Driver{
			Read: func() (statetest.Snapshot, error) {
				current, err := sch.GetJob(job.ID)
				if err != nil {
					return statetest.Snapshot{}, err
				}
				h, err := sch.GetJobHistory(job.ID)
				if err != nil {
					return statetest.Snapshot{}, err
				}
				data, err := json.Marshal(schedulerEvidence{Job: current, History: h, Calls: calls, Events: sink.snapshot(), CallbackBound: current.JobFunc != nil})
				return statetest.Snapshot{State: string(current.Status), Evidence: string(data)}, err
			},
			Apply: func(event string) error {
				if event == "cancel" {
					return sch.CancelJob(job.ID)
				}
				if event == "rebind" {
					current, err := sch.GetJob(job.ID)
					if err != nil {
						return err
					}
					_, err = sch.ResumeJob(current)
					return err
				}
				current, err := sch.GetJob(job.ID)
				if err != nil {
					return err
				}
				current.Status = JobStatus(event)
				_, err = store.CompareAndSwapJob(current.Revision, current)
				return err
			},
			Close: func() error { return nil },
		}, nil
	}}
}

func TestSchedulerPublicStateMatrix(t *testing.T) {
	// This oracle is declared independently of validJobTransition.
	states := []string{"pending", "running", "completed", "failed", "cancelled"}
	spec := statetest.Spec{States: states, Events: []string{"cancel", "rebind"}}
	for _, state := range states {
		for _, event := range spec.Events {
			cell := statetest.Cell{From: state, Event: event, Outcome: statetest.Refuse, MatchError: func(err error) bool { return errors.Is(err, ErrJobTransition) }}
			switch {
			case event == "cancel" && (state == "pending" || state == "running"):
				cell.Outcome = statetest.Accept
				cell.To = "cancelled"
				cell.MatchError = nil
				cell.Check = schedulerEffect("cancel", false)
			case event == "cancel" && state == "cancelled":
				cell.Outcome = statetest.Accept
				cell.To = "cancelled"
				cell.MatchError = nil
				cell.Check = func(b, a statetest.Snapshot) error {
					if b != a {
						return errSchedulerEvidence
					}
					return nil
				}
			case event == "rebind" && (state == "pending" || state == "failed"):
				cell.Outcome = statetest.Accept
				cell.To = "pending"
				cell.MatchError = nil
				cell.Check = schedulerEffect("rebind", false)
			}
			spec.Cells = append(spec.Cells, cell)
		}
	}
	r, err := statetest.RunMatrix(spec, schedulerStateAdapter())
	if err != nil || r.Executed != 10 || r.Excluded != 0 {
		t.Fatalf("matrix %+v error %v", r, err)
	}
	for _, seed := range []uint64{1, 7, 20261226} {
		r, err = statetest.RunSequence(spec, schedulerStateAdapter(), "pending", seed, 50)
		if err != nil || r.Executed != 50 {
			t.Fatalf("sequence %+v error %v", r, err)
		}
	}
}

func TestAtomicCASStateMatrix(t *testing.T) {
	states := []string{"pending", "running", "completed", "failed", "cancelled"}
	spec := statetest.Spec{States: states, Events: []string{"pending", "running", "completed", "failed", "cancelled", "unknown"}}
	allowed := map[string]map[string]bool{"pending": {"pending": true, "running": true, "cancelled": true}, "running": {"pending": true, "completed": true, "failed": true, "cancelled": true}, "failed": {"pending": true}}
	for _, state := range states {
		for _, event := range spec.Events {
			cell := statetest.Cell{From: state, Event: event, Outcome: statetest.Refuse, MatchError: func(err error) bool { return errors.Is(err, ErrJobTransition) }}
			if allowed[state][event] {
				cell.Outcome = statetest.Accept
				cell.To = event
				cell.MatchError = nil
				cell.Check = schedulerEffect(event, true)
			}
			spec.Cells = append(spec.Cells, cell)
		}
	}
	r, err := statetest.RunMatrix(spec, schedulerStateAdapter())
	if err != nil || r.Executed != 30 || r.Excluded != 0 {
		t.Fatalf("CAS matrix %+v error %v", r, err)
	}
}

// A composite event may represent an explicit interleaving. The adapter owns
// the barriers and reads real durable-shaped records after both actors finish.
func TestSchedulerCancellationInterleavingContract(t *testing.T) {
	const event = "cancel after callback entry, before completion"
	spec := statetest.Spec{
		States: []string{"pending", "cancelled"}, Events: []string{event},
		Cells: []statetest.Cell{
			{From: "pending", Event: event, Outcome: statetest.Accept, To: "cancelled", Check: func(before, after statetest.Snapshot) error {
				b, err := decodeSchedulerEvidence(before)
				if err != nil {
					return err
				}
				a, err := decodeSchedulerEvidence(after)
				if err != nil {
					return err
				}
				if len(b.History) != 1 || len(a.History) != 2 || a.History[0] != b.History[0] || a.Calls != b.Calls+1 || a.Job.Revision != b.Job.Revision+2 || a.Job.AttemptID == "" || !a.CallbackBound || !b.CallbackBound || !reflect.DeepEqual(a.Events, append(append([]string(nil), b.Events...), EventTypeJobStarted, EventTypeJobCancelled)) {
					return errSchedulerEvidence
				}
				final := a.History[1]
				if final.Status != "cancelled" || final.AttemptID != a.Job.AttemptID || final.EndTime.IsZero() || final.EndTime.Before(final.StartTime) {
					return errSchedulerEvidence
				}
				return nil
			}},
			{From: "cancelled", Event: event, Outcome: statetest.Exclude, Reason: "requires an incoming pending occurrence and a newly entered callback"},
		}}
	adapter := statetest.Adapter{Name: "real callback cancellation interleaving", Setup: func(_ string) (statetest.Driver, error) {
		store := NewMemoryJobStore(time.Hour)
		sink := &matrixEventSink{}
		sch := NewScheduler(store, WithLogger(&mockLogger{}), WithEventEmitter(sink))
		sch.ctx = context.Background()
		sch.jobQueue = make(chan Job, 1)
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		started := false
		old := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		due := time.Now().Add(-time.Minute)
		job := Job{ID: "barrier", Name: "barrier", Status: JobStatusPending, RunAt: due, NextRun: &due, JobFunc: func(context.Context) error { calls.Add(1); close(entered); <-release; return nil }}
		if err := store.AddJob(job); err != nil {
			return statetest.Driver{}, err
		}
		if err := store.AddJobExecution(JobExecution{JobID: job.ID, AttemptID: "previous", Status: "completed", StartTime: old, EndTime: old.Add(time.Second)}); err != nil {
			return statetest.Driver{}, err
		}
		timeoutErr := errors.New("callback barrier timeout")
		return statetest.Driver{
			Read: func() (statetest.Snapshot, error) {
				current, err := sch.GetJob(job.ID)
				if err != nil {
					return statetest.Snapshot{}, err
				}
				history, err := sch.GetJobHistory(job.ID)
				if err != nil {
					return statetest.Snapshot{}, err
				}
				data, err := json.Marshal(schedulerEvidence{Job: current, History: history, Calls: int(calls.Load()), Events: sink.snapshot(), CallbackBound: current.JobFunc != nil})
				return statetest.Snapshot{State: string(current.Status), Evidence: string(data)}, err
			},
			Apply: func(string) error {
				sch.checkAndDispatchJobs()
				var snapshot Job
				select {
				case snapshot = <-sch.jobQueue:
				default:
					return errSchedulerEvidence
				}
				started = true
				go func() { defer close(done); sch.executeJob(snapshot) }()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					close(release)
					return timeoutErr
				}
				err := sch.CancelJob(job.ID)
				close(release)
				select {
				case <-done:
					return err
				case <-time.After(5 * time.Second):
					return timeoutErr
				}
			},
			Close: func() error {
				if !started {
					return nil
				}
				select {
				case <-done:
					return nil
				case <-time.After(5 * time.Second):
					return timeoutErr
				}
			},
		}, nil
	}}
	report, err := statetest.RunMatrix(spec, adapter)
	if err != nil || report.Executed != 1 || report.Excluded != 1 {
		t.Fatalf("interleaving matrix %+v: %v", report, err)
	}
}
