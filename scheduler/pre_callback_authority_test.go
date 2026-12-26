package scheduler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Block after claim and before recording execution. Another scheduler can
// cancel the canonical job while the first has not entered its callback.
type preCallbackBlockedStore struct {
	*MemoryJobStore
	entered chan struct{}
	release chan struct{}
}

func (s *preCallbackBlockedStore) AddJobExecution(execution JobExecution) error {
	close(s.entered)
	<-s.release
	return s.MemoryJobStore.AddJobExecution(execution)
}

func TestStateAuthorityRemoteCancelBeforeCallback(t *testing.T) {
	first, store := stateAuthorityHarness(t, 1)
	blocked := &preCallbackBlockedStore{MemoryJobStore: store, entered: make(chan struct{}), release: make(chan struct{})}
	first.jobStore = blocked
	second := NewScheduler(store, WithLogger(&mockLogger{}))
	second.ctx = context.Background()

	var calls atomic.Int32
	stateAuthorityDueJob(t, store, "remote-cancel-before-callback", func(context.Context) error {
		calls.Add(1)
		return nil
	})
	first.checkAndDispatchJobs()
	require.Len(t, first.jobQueue, 1)
	done := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(blocked.release) }) }
	t.Cleanup(release)
	go func() { defer close(done); first.executeJob(<-first.jobQueue) }()
	select {
	case <-blocked.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not reach history barrier")
	}
	claimed, err := store.GetJob("remote-cancel-before-callback")
	require.NoError(t, err)
	require.Equal(t, JobStatusRunning, claimed.Status)
	require.NotEmpty(t, claimed.AttemptID)
	require.NoError(t, second.CancelJob(claimed.ID))
	cancelled, err := store.GetJob(claimed.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusCancelled, cancelled.Status)
	require.Equal(t, claimed.AttemptID, cancelled.AttemptID)
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not settle")
	}
	require.Zero(t, calls.Load(), "a callback must not start after observed cancellation")
	actual, err := store.GetJob(claimed.ID)
	require.NoError(t, err)
	require.NotNil(t, actual.JobFunc)
	cancelled.JobFunc, actual.JobFunc = nil, nil
	require.Equal(t, cancelled, actual, "late worker must not replace cancelled authority")
	history, err := store.GetJobExecutions(claimed.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, claimed.AttemptID, history[0].AttemptID)
	require.Equal(t, string(JobStatusCancelled), history[0].Status)
	require.False(t, history[0].EndTime.IsZero())
	require.Empty(t, first.active)
}

type preCallbackUnknownStore struct {
	*MemoryJobStore
	unknown atomic.Bool
}

func (s *preCallbackUnknownStore) AddJobExecution(execution JobExecution) error {
	if err := s.MemoryJobStore.AddJobExecution(execution); err != nil {
		return err
	}
	s.unknown.Store(true)
	return nil
}

func (s *preCallbackUnknownStore) GetJob(id string) (Job, error) {
	if s.unknown.Swap(false) {
		return Job{}, errors.New("synthetic pre-callback readback unavailable")
	}
	return s.MemoryJobStore.GetJob(id)
}

func TestStateAuthorityUnknownBeforeCallbackHolds(t *testing.T) {
	first, store := stateAuthorityHarness(t, 1)
	first.jobStore = &preCallbackUnknownStore{MemoryJobStore: store}
	var calls atomic.Int32
	j := stateAuthorityDueJob(t, store, "unknown-before-callback", func(context.Context) error {
		calls.Add(1)
		return nil
	})
	j.IsRecurring = true
	j.Schedule = "* * * * *"
	require.NoError(t, store.UpdateJob(j))
	first.checkAndDispatchJobs()
	require.Len(t, first.jobQueue, 1)
	first.executeJob(<-first.jobQueue)
	require.Zero(t, calls.Load(), "unproved authority must not execute a callback")
	actual, err := store.GetJob(j.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusRunning, actual.Status)
	require.NotEmpty(t, actual.AttemptID)
	history, err := store.GetJobExecutions(j.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, actual.AttemptID, history[0].AttemptID)
	require.Equal(t, string(JobStatusRunning), history[0].Status)
	require.True(t, history[0].EndTime.IsZero(), "unknown admission stays open for reconciliation")
	require.Empty(t, first.active)
	first.checkAndDispatchJobs()
	require.Empty(t, first.jobQueue, "do not replay or advance a held recurring attempt")
}

func TestStateAuthorityCurrentBeforeCallbackRuns(t *testing.T) {
	first, store := stateAuthorityHarness(t, 1)
	var calls atomic.Int32
	j := stateAuthorityDueJob(t, store, "current-before-callback", func(context.Context) error {
		calls.Add(1)
		return nil
	})
	first.checkAndDispatchJobs()
	require.Len(t, first.jobQueue, 1)
	first.executeJob(<-first.jobQueue)
	require.EqualValues(t, 1, calls.Load())
	actual, err := store.GetJob(j.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusCompleted, actual.Status)
	history, err := store.GetJobExecutions(j.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, actual.AttemptID, history[0].AttemptID)
	require.Equal(t, string(JobStatusCompleted), history[0].Status)
}
