package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Each scheduler keeps its own stateMu. Pause after the real pending read
// and before the real CAS, outside the shared memory store's locks.
type cronPollBarrierStore struct {
	*MemoryJobStore
	done, dispatch <-chan struct{}
	scanned, claim chan struct{}
	scans, claims  int
	expected       uint64
	proposed       Job
	claimErr       error
}

func (s *cronPollBarrierStore) GetPendingJobs() ([]Job, error) {
	jobs, err := s.MemoryJobStore.GetPendingJobs()
	s.scans++
	if s.scans == 1 {
		close(s.scanned)
		select {
		case <-s.dispatch:
		case <-s.done:
		}
	}
	return jobs, err
}

func (s *cronPollBarrierStore) CompareAndSwapJob(revision uint64, job Job) (Job, error) {
	s.claims++
	s.expected, s.proposed = revision, job
	select {
	case <-s.claim:
	case <-s.done:
	}
	current, err := s.MemoryJobStore.CompareAndSwapJob(revision, job)
	s.claimErr = err
	return current, err
}

func TestStateAuthorityConcurrentCronPollOccurrence(t *testing.T) {
	for _, winner := range []string{"cron", "poll"} {
		t.Run(winner+"-wins", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { competeCronPoll(t, winner) })
		})
	}
}

func competeCronPoll(t *testing.T, winner string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var actors sync.WaitGroup
	defer func() {
		cancel() // release every barrier even on a failed assertion
		joined := make(chan struct{})
		go func() { actors.Wait(); close(joined) }()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Error("cron and poll actors did not stop")
		}
	}()

	registered, store := stateAuthorityHarness(t, 1)
	dispatch, finish := make(chan struct{}), make(chan struct{})
	barrier := func() *cronPollBarrierStore {
		return &cronPollBarrierStore{MemoryJobStore: store, done: ctx.Done(), dispatch: dispatch,
			scanned: make(chan struct{}), claim: make(chan struct{})}
	}
	cronStore, pollStore := barrier(), barrier()
	registered.ctx, registered.jobStore = ctx, cronStore
	poll := NewScheduler(pollStore, WithLogger(&mockLogger{}), WithQueueSize(1), WithCheckInterval(time.Second))
	poll.ctx, poll.jobQueue = ctx, make(chan Job, 1)
	var calls atomic.Int32
	job := stateAuthorityDueJob(t, store, "cron-poll", func(callback context.Context) error {
		calls.Add(1)
		select {
		case <-finish:
			return nil
		case <-callback.Done():
			return callback.Err()
		}
	})
	job.IsRecurring, job.Schedule = true, "* * * * *"
	require.NoError(t, store.UpdateJob(job))
	due, err := store.GetJob(job.ID)
	require.NoError(t, err)
	registered.registerWithCron(due)
	entries := registered.cronScheduler.Entries()
	require.Len(t, entries, 1)

	// Run the registered callback and a real dispatcher tick without Start's
	// extra initial scan. Only the first ticker wait advances virtual time.
	actors.Go(entries[0].Job.Run)
	poll.wg.Add(1)
	actors.Go(poll.dispatchPendingJobs)
	select {
	case <-pollStore.scanned:
	case <-time.After(2 * time.Second):
		t.Fatal("poll did not reach its pending read")
	}
	synctest.Wait()
	require.Equal(t, 1, cronStore.scans)
	require.Empty(t, registered.jobQueue)
	require.Empty(t, poll.jobQueue)
	close(dispatch)
	synctest.Wait()
	for _, s := range []*Scheduler{registered, poll} {
		require.Len(t, s.jobQueue, 1)
		snapshot := <-s.jobQueue
		require.Equal(t, due.ID, snapshot.ID)
		require.Equal(t, due.Revision, snapshot.Revision)
		require.Equal(t, due.NextRun, snapshot.NextRun)
		actors.Go(func() { s.executeJob(snapshot) })
	}
	synctest.Wait()
	for _, side := range []*cronPollBarrierStore{cronStore, pollStore} {
		require.Equal(t, 1, side.claims)
		require.Equal(t, due.Revision, side.expected)
		require.Equal(t, JobStatusRunning, side.proposed.Status)
		require.NotEmpty(t, side.proposed.AttemptID)
	}
	require.NotEqual(t, cronStore.proposed.AttemptID, pollStore.proposed.AttemptID)
	require.Zero(t, calls.Load())

	first, second := cronStore, pollStore
	if winner == "poll" {
		first, second = second, first
	}
	close(first.claim)
	synctest.Wait()
	require.NoError(t, first.claimErr)
	require.EqualValues(t, 1, calls.Load())
	close(second.claim)
	synctest.Wait()
	require.ErrorIs(t, second.claimErr, ErrJobRevisionConflict)
	running, err := store.GetJob(due.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusRunning, running.Status)
	require.Equal(t, due.Revision+1, running.Revision)
	require.Equal(t, first.proposed.AttemptID, running.AttemptID)
	open, err := store.GetJobExecutions(due.ID)
	require.NoError(t, err)
	require.Len(t, open, 1)
	require.Equal(t, running.AttemptID, open[0].AttemptID)
	require.Equal(t, string(JobStatusRunning), open[0].Status)
	require.True(t, open[0].EndTime.IsZero())

	close(finish)
	synctest.Wait()
	require.EqualValues(t, 1, calls.Load())
	require.Equal(t, 1, pollStore.scans)
	require.Equal(t, 1, cronStore.scans)
	history, err := store.GetJobExecutions(due.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	row := history[0]
	require.Equal(t, due.ID, row.JobID)
	require.Equal(t, running.AttemptID, row.AttemptID)
	require.Equal(t, open[0].StartTime, row.StartTime)
	require.Equal(t, string(JobStatusCompleted), row.Status)
	require.Empty(t, row.Error)
	require.False(t, row.EndTime.IsZero())
	next, err := store.GetJob(due.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusPending, next.Status)
	require.Equal(t, running.Revision+1, next.Revision)
	require.Equal(t, row.AttemptID, next.AttemptID)
	require.Equal(t, &row.EndTime, next.LastRun)
	require.NotNil(t, next.NextRun)
	require.True(t, next.NextRun.Equal(row.EndTime.Truncate(time.Minute).Add(time.Minute)))
}
