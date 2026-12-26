package scheduler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/stretchr/testify/require"
)

func stateAuthorityHarness(t *testing.T, queueSize int) (*Scheduler, *MemoryJobStore) {
	t.Helper()
	store := NewMemoryJobStore(time.Hour)
	s := NewScheduler(store, WithLogger(&mockLogger{}), WithQueueSize(queueSize))
	s.ctx = context.Background()
	s.jobQueue = make(chan Job, queueSize)
	return s, store
}

func stateAuthorityDueJob(t *testing.T, store *MemoryJobStore, id string, fn JobFunc) Job {
	t.Helper()
	now := time.Now().Add(-time.Minute)
	j := Job{ID: id, Name: id, RunAt: now, NextRun: &now, Status: JobStatusPending, JobFunc: fn}
	require.NoError(t, store.AddJob(j))
	return j
}

func TestStateAuthorityQueueSaturation(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	stateAuthorityDueJob(t, store, "first", func(context.Context) error { return nil })
	stateAuthorityDueJob(t, store, "second", func(context.Context) error { return nil })
	s.checkAndDispatchJobs()
	require.Len(t, s.jobQueue, 1)
	s.executeJob(<-s.jobQueue)
	s.checkAndDispatchJobs()
	require.Len(t, s.jobQueue, 1, "the formerly saturated job must be dispatchable, not abandoned as running")
	s.executeJob(<-s.jobQueue)
	for _, id := range []string{"first", "second"} {
		job, err := store.GetJob(id)
		require.NoError(t, err)
		require.Equal(t, JobStatusCompleted, job.Status)
	}
}

func TestStateAuthorityCancelQueued(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	var calls atomic.Int32
	stateAuthorityDueJob(t, store, "cancel-queued", func(context.Context) error { calls.Add(1); return nil })
	s.checkAndDispatchJobs()
	require.Len(t, s.jobQueue, 1)
	require.NoError(t, s.CancelJob("cancel-queued"))
	s.executeJob(<-s.jobQueue)
	job, err := store.GetJob("cancel-queued")
	require.NoError(t, err)
	require.Zero(t, calls.Load(), "cancelled queued work must not execute")
	require.Equal(t, JobStatusCancelled, job.Status)
}

func TestStateAuthorityCancelRunning(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	stateAuthorityDueJob(t, store, "cancel-running", func(context.Context) error { close(entered); <-release; return nil })
	s.checkAndDispatchJobs()
	go func() { defer close(done); s.executeJob(<-s.jobQueue) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("callback did not start")
	}
	err := s.CancelJob("cancel-running")
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("callback did not finish")
	}
	require.NoError(t, err)
	job, err := store.GetJob("cancel-running")
	require.NoError(t, err)
	require.Equal(t, JobStatusCancelled, job.Status, "late completion must not resurrect a cancelled job")
}

func TestStateAuthorityCronPollClaim(t *testing.T) {
	s, store := stateAuthorityHarness(t, 3)
	var calls atomic.Int32
	j := stateAuthorityDueJob(t, store, "recurring", func(context.Context) error { calls.Add(1); return nil })
	j.IsRecurring = true
	j.Schedule = "* * * * *"
	require.NoError(t, store.UpdateJob(j))
	s.registerWithCron(j)
	entries := s.cronScheduler.Entries()
	require.Len(t, entries, 1)
	// Run the exact registered cron callback, then the polling callback for the same due job.
	entries[0].Job.Run()
	s.checkAndDispatchJobs()
	for len(s.jobQueue) > 0 {
		s.executeJob(<-s.jobQueue)
	}
	require.EqualValues(t, 1, calls.Load(), "one occurrence may have only one execution")
}

func TestStateAuthorityPanicTerminal(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	stateAuthorityDueJob(t, store, "panic", func(context.Context) error { panic("synthetic callback panic") })
	s.checkAndDispatchJobs()
	s.executeJob(<-s.jobQueue)
	job, err := store.GetJob("panic")
	require.NoError(t, err)
	require.Equal(t, JobStatusFailed, job.Status)
	history, err := store.GetJobExecutions(job.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, string(JobStatusFailed), history[0].Status)
	require.False(t, history[0].EndTime.IsZero())
}

func TestStateAuthorityRecoveredMissingCallback(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	now := time.Now().Add(-time.Minute)
	persist := NewMemoryPersistenceHandler()
	require.NoError(t, persist.Save([]Job{{ID: "recovered", Status: JobStatusPending, RunAt: now, NextRun: &now, JobFunc: func(context.Context) error { return nil }}}))
	_, err := store.LoadJobs(persist)
	require.NoError(t, err)
	s.checkAndDispatchJobs()
	for len(s.jobQueue) > 0 {
		s.executeJob(<-s.jobQueue)
	}
	job, err := store.GetJob("recovered")
	require.NoError(t, err)
	require.NotEqual(t, JobStatusCompleted, job.Status, "deserialized nil callback cannot report successful work")
}

func TestStateAuthoritySharedStoreClaim(t *testing.T) {
	first, store := stateAuthorityHarness(t, 1)
	second := NewScheduler(store, WithLogger(&mockLogger{}))
	second.ctx = context.Background()
	second.jobQueue = make(chan Job, 1)
	var calls atomic.Int32
	stateAuthorityDueJob(t, store, "shared", func(context.Context) error { calls.Add(1); return nil })
	first.checkAndDispatchJobs()
	second.checkAndDispatchJobs()
	require.Len(t, first.jobQueue, 1)
	require.Len(t, second.jobQueue, 1)
	start, done := make(chan struct{}), make(chan struct{}, 2)
	for _, s := range []*Scheduler{first, second} {
		go func() {
			<-start
			s.executeJob(<-s.jobQueue)
			done <- struct{}{}
		}()
	}
	close(start)
	for range 2 {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("claim did not terminate")
		}
	}
	require.EqualValues(t, 1, calls.Load())
	job, err := store.GetJob("shared")
	require.NoError(t, err)
	require.Equal(t, JobStatusCompleted, job.Status)
	history, err := store.GetJobExecutions(job.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.NotEmpty(t, history[0].AttemptID)
	require.Equal(t, job.AttemptID, history[0].AttemptID)
}

func TestStateAuthorityRebindInvalidatesQueuedSnapshot(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	var old, newCalls atomic.Int32
	stateAuthorityDueJob(t, store, "rebind", func(context.Context) error { old.Add(1); return nil })
	s.checkAndDispatchJobs()
	job, err := store.GetJob("rebind")
	require.NoError(t, err)
	job.JobFunc = func(context.Context) error { newCalls.Add(1); return nil }
	_, err = s.ResumeJob(job)
	require.NoError(t, err)
	_, err = s.ResumeJob(job)
	require.ErrorIs(t, err, ErrJobRevisionConflict)
	s.executeJob(<-s.jobQueue)
	require.Zero(t, old.Load())
	require.Zero(t, newCalls.Load())
	s.checkAndDispatchJobs()
	require.Len(t, s.jobQueue, 1)
	s.executeJob(<-s.jobQueue)
	require.EqualValues(t, 1, newCalls.Load())
}

// Simulates a pre-revision custom store which uses the established interface
// and does not round-trip new revision or attempt fields.
type stateAuthorityLegacyStore struct{ JobStore }

func (s stateAuthorityLegacyStore) GetJob(id string) (Job, error) {
	job, err := s.JobStore.GetJob(id)
	job.Revision, job.AttemptID = 0, ""
	return job, err
}

func (s stateAuthorityLegacyStore) GetPendingJobs() ([]Job, error) {
	jobs, err := s.JobStore.GetPendingJobs()
	for i := range jobs {
		jobs[i].Revision, jobs[i].AttemptID = 0, ""
	}
	return jobs, err
}

func TestStateAuthorityLegacySingleScheduler(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	s.jobStore = stateAuthorityLegacyStore{store}
	var calls atomic.Int32
	stateAuthorityDueJob(t, store, "legacy", func(context.Context) error { calls.Add(1); return nil })
	s.checkAndDispatchJobs()
	s.executeJob(<-s.jobQueue)
	job, err := store.GetJob("legacy")
	require.NoError(t, err)
	require.Equal(t, JobStatusCompleted, job.Status)
	require.EqualValues(t, 1, calls.Load())
}

func TestStateAuthorityStopDoesNotReplaceActiveGeneration(t *testing.T) {
	store := NewMemoryJobStore(time.Hour)
	s := NewScheduler(store, WithWorkerCount(1), WithQueueSize(1), WithCheckInterval(time.Hour), WithLogger(&mockLogger{}))
	entered, release := make(chan struct{}), make(chan struct{})
	stateAuthorityDueJob(t, store, "stopping", func(context.Context) error { close(entered); <-release; return nil })
	require.NoError(t, s.Start(context.Background()))
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Stop(stopCtx)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("callback did not begin")
	}
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, s.Stop(stopCtx), ErrSchedulerShutdownTimeout)
	require.ErrorIs(t, s.Start(context.Background()), ErrSchedulerShutdownTimeout)
	close(release)
	select {
	case <-s.stopDone:
	case <-time.After(time.Second):
		t.Fatal("old generation did not drain")
	}
	require.NoError(t, s.Start(context.Background()))
	job, err := store.GetJob("stopping")
	require.NoError(t, err)
	require.Equal(t, JobStatusFailed, job.Status)
}

func TestStateAuthorityStoreGraphAndRevision(t *testing.T) {
	_, store := stateAuthorityHarness(t, 1)
	stateAuthorityDueJob(t, store, "graph", func(context.Context) error { return nil })
	job, err := store.GetJob("graph")
	require.NoError(t, err)
	old := job
	job.Status = JobStatusCompleted
	_, err = store.CompareAndSwapJob(job.Revision, job)
	require.ErrorIs(t, err, ErrJobTransition)
	require.NoError(t, store.DeleteJob(job.ID))
	require.NoError(t, store.AddJob(old))
	_, err = store.CompareAndSwapJob(old.Revision, old)
	require.ErrorIs(t, err, ErrJobRevisionConflict)
	current, err := store.GetJob(job.ID)
	require.NoError(t, err)
	*current.NextRun = time.Now().Add(time.Hour)
	again, err := store.GetJob(job.ID)
	require.NoError(t, err)
	require.True(t, again.NextRun.Before(time.Now()))
}

func TestStateAuthorityRecoveryRequiresExplicitRebind(t *testing.T) {
	m := NewModule().(*SchedulerModule)
	app := newMockApp()
	persist := NewMemoryPersistenceHandler()
	now := time.Now().Add(-time.Minute)
	require.NoError(t, persist.Save([]Job{{ID: "interrupted", Status: JobStatusRunning, RunAt: now, NextRun: &now}}))
	app.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(&SchedulerConfig{
		WorkerCount: 1, QueueSize: 1, StorageType: "memory",
		CheckInterval: time.Hour, ShutdownTimeout: time.Second, RetentionDays: 1,
		PersistenceBackend: PersistenceBackendMemory, PersistenceHandler: persist,
	}))
	require.NoError(t, m.Init(app))
	job, err := m.GetJob("interrupted")
	require.NoError(t, err)
	require.Equal(t, JobStatusFailed, job.Status)
	require.Contains(t, job.LastError, "outcome unknown")
	_, err = m.ResumeJob(job)
	require.ErrorIs(t, err, ErrJobCallbackUnavailable)
	ran := make(chan struct{})
	job.JobFunc = func(context.Context) error { close(ran); return nil }
	_, err = m.ResumeJob(job)
	require.NoError(t, err)
	require.NoError(t, m.Start(context.Background()))
	defer func() { _ = m.Stop(context.Background()) }()
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("rebound callback did not run")
	}
	require.Eventually(t, func() bool {
		got, err := m.GetJob(job.ID)
		return err == nil && got.Status == JobStatusCompleted
	}, time.Second, time.Millisecond)
}

func TestStateAuthorityRawStoreRecoveryRevision(t *testing.T) {
	store := NewMemoryJobStore(time.Hour)
	persist := NewMemoryPersistenceHandler()
	require.NoError(t, persist.Save([]Job{
		{ID: "running", Revision: 389, Status: JobStatusRunning},
		{ID: "unknown", Revision: 400, Status: "invalid"},
	}))
	_, err := store.LoadJobs(persist)
	require.NoError(t, err)
	for _, id := range []string{"running", "unknown"} {
		job, err := store.GetJob(id)
		require.NoError(t, err)
		require.Equal(t, JobStatusFailed, job.Status)
		require.Greater(t, job.Revision, uint64(400))
		require.Contains(t, job.LastError, "explicit rebind required")
	}
}

func TestStateAuthorityRecurringOccurrences(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	var calls atomic.Int32
	j := stateAuthorityDueJob(t, store, "recurring-positive", func(context.Context) error { calls.Add(1); return nil })
	j.IsRecurring = true
	j.Schedule = "* * * * *"
	require.NoError(t, store.UpdateJob(j))
	s.checkAndDispatchJobs()
	s.executeJob(<-s.jobQueue)
	current, err := store.GetJob(j.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusPending, current.Status)
	require.NotEmpty(t, current.AttemptID)
	require.True(t, current.NextRun.After(time.Now()))
	s.checkAndDispatchJobs()
	require.Empty(t, s.jobQueue)
	priorAttempt := current.AttemptID
	due := time.Now().Add(-time.Second)
	current.NextRun = &due
	_, err = store.CompareAndSwapJob(current.Revision, current)
	require.NoError(t, err)
	s.checkAndDispatchJobs()
	require.Len(t, s.jobQueue, 1)
	s.executeJob(<-s.jobQueue)
	current, err = store.GetJob(j.ID)
	require.NoError(t, err)
	require.Equal(t, JobStatusPending, current.Status)
	require.NotEqual(t, priorAttempt, current.AttemptID)
	require.EqualValues(t, 2, calls.Load())
	history, err := store.GetJobExecutions(j.ID)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.NotEqual(t, history[0].AttemptID, history[1].AttemptID)
}

func TestStateAuthorityModuleStopDuringPresave(t *testing.T) {
	handler := newBlockingPersistenceHandler()
	m := NewModule().(*SchedulerModule)
	app := newMockApp()
	app.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(&SchedulerConfig{
		WorkerCount: 1, QueueSize: 1, StorageType: "memory",
		CheckInterval: time.Hour, ShutdownTimeout: time.Second, RetentionDays: 1,
		PersistenceBackend: PersistenceBackendCustom, PersistenceHandler: handler,
	}))
	require.NoError(t, m.Init(app))
	require.NoError(t, m.Start(context.Background()))
	done := make(chan error, 1)
	go func() { done <- m.Stop(context.Background()) }()
	defer func() {
		close(handler.release)
		<-done
	}()
	select {
	case <-handler.entered:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not reach presave")
	}
	require.ErrorIs(t, m.Start(context.Background()), ErrSchedulerShutdownInProgress)
	require.ErrorIs(t, m.Stop(context.Background()), ErrSchedulerShutdownInProgress)
	metrics := m.CollectMetrics(context.Background())
	require.Equal(t, 1.0, metrics.Values["stopping"])
	require.Equal(t, 1.0, metrics.Values["running"])
}

func TestStateAuthorityModuleTimedOutStopRetry(t *testing.T) {
	m := NewModule().(*SchedulerModule)
	app := newMockApp()
	app.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(&SchedulerConfig{
		WorkerCount: 1, QueueSize: 1, StorageType: "memory",
		CheckInterval: time.Hour, ShutdownTimeout: time.Second, RetentionDays: 1,
		PersistenceBackend: PersistenceBackendNone,
	}))
	require.NoError(t, m.Init(app))
	entered, release := make(chan struct{}), make(chan struct{})
	_, err := m.ScheduleJob(Job{Name: "active", RunAt: time.Now().Add(-time.Second),
		JobFunc: func(context.Context) error { close(entered); <-release; return nil }})
	require.NoError(t, err)
	require.NoError(t, m.Start(context.Background()))
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		_ = m.Stop(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("callback did not begin")
	}
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, m.Stop(stopCtx), ErrSchedulerShutdownTimeout)
	require.ErrorIs(t, m.Stop(stopCtx), ErrSchedulerShutdownTimeout)
	require.ErrorIs(t, m.Start(context.Background()), ErrSchedulerShutdownInProgress)
	close(release)
	require.NoError(t, m.Stop(context.Background()))
	require.NoError(t, m.Start(context.Background()))
}

type stateAuthorityLostFinalizeACK struct {
	*MemoryJobStore
	historyOverwrites atomic.Int32
}

func (s *stateAuthorityLostFinalizeACK) FinalizeJobExecution(revision uint64, job Job, execution JobExecution) (Job, error) {
	_, err := s.MemoryJobStore.FinalizeJobExecution(revision, job, execution)
	if err != nil {
		return Job{}, err
	}
	return Job{}, errors.New("synthetic lost finalization acknowledgement")
}

func (s *stateAuthorityLostFinalizeACK) UpdateJobExecution(execution JobExecution) error {
	s.historyOverwrites.Add(1)
	return s.MemoryJobStore.UpdateJobExecution(execution)
}

func TestStateAuthorityLostFinalizeACK(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	failing := &stateAuthorityLostFinalizeACK{MemoryJobStore: store}
	s.jobStore = failing
	stateAuthorityDueJob(t, store, "lost-ack", func(context.Context) error { return nil })
	s.checkAndDispatchJobs()
	s.executeJob(<-s.jobQueue)
	job, err := store.GetJob("lost-ack")
	require.NoError(t, err)
	require.Equal(t, JobStatusCompleted, job.Status)
	history, err := store.GetJobExecutions(job.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, string(JobStatusCompleted), history[0].Status, "already committed success must survive acknowledgement loss")
	require.Zero(t, failing.historyOverwrites.Load(), "no unconditional terminal-history overwrite")
}

type stateAuthorityUnknownFinalize struct {
	*MemoryJobStore
	historyOverwrites atomic.Int32
}

func (s *stateAuthorityUnknownFinalize) FinalizeJobExecution(uint64, Job, JobExecution) (Job, error) {
	return Job{}, errors.New("synthetic unavailable transaction acknowledgement")
}

func (s *stateAuthorityUnknownFinalize) UpdateJobExecution(execution JobExecution) error {
	s.historyOverwrites.Add(1)
	return s.MemoryJobStore.UpdateJobExecution(execution)
}

func TestStateAuthorityUnknownFinalizePreservesAuthority(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	failing := &stateAuthorityUnknownFinalize{MemoryJobStore: store}
	s.jobStore = failing
	stateAuthorityDueJob(t, store, "unknown-ack", func(context.Context) error { return nil })
	s.checkAndDispatchJobs()
	s.executeJob(<-s.jobQueue)
	job, err := store.GetJob("unknown-ack")
	require.NoError(t, err)
	require.Equal(t, JobStatusRunning, job.Status, "unproved outcome remains unresolved; do not falsely replay or finalize")
	history, err := store.GetJobExecutions(job.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, string(JobStatusRunning), history[0].Status)
	require.Zero(t, failing.historyOverwrites.Load())
	s.checkAndDispatchJobs()
	require.Empty(t, s.jobQueue)
}

func TestStateAuthorityAtomicCancellationClosesOnlyOpenAttempt(t *testing.T) {
	first, store := stateAuthorityHarness(t, 1)
	second := NewScheduler(store, WithLogger(&mockLogger{}))
	second.ctx = context.Background()
	second.jobQueue = make(chan Job, 1)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	stateAuthorityDueJob(t, store, "remote-cancel", func(context.Context) error { close(entered); <-release; return nil })
	first.checkAndDispatchJobs()
	go func() { defer close(done); first.executeJob(<-first.jobQueue) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("callback did not begin")
	}
	err := second.CancelJob("remote-cancel")
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("callback did not finish")
	}
	require.NoError(t, err)
	job, err := store.GetJob("remote-cancel")
	require.NoError(t, err)
	require.Equal(t, JobStatusCancelled, job.Status)
	history, err := store.GetJobExecutions(job.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, string(JobStatusCancelled), history[0].Status)
	execution := history[0]
	execution.Error = "not-authorized replacement"
	_, err = store.FinalizeJobExecution(job.Revision, job, execution)
	require.ErrorIs(t, err, ErrJobRevisionConflict)
	history, err = store.GetJobExecutions(job.ID)
	require.NoError(t, err)
	require.NotEqual(t, execution.Error, history[0].Error)
}

func TestStateAuthorityModulePreStopExcludesRestart(t *testing.T) {
	m := NewModule().(*SchedulerModule)
	app := newMockApp()
	app.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(&SchedulerConfig{
		WorkerCount: 1, QueueSize: 1, StorageType: "memory",
		CheckInterval: time.Hour, ShutdownTimeout: time.Second, RetentionDays: 1,
		PersistenceBackend: PersistenceBackendNone,
	}))
	require.NoError(t, m.Init(app))
	require.NoError(t, m.Start(context.Background()))
	require.NoError(t, m.PreStop(context.Background()))
	require.ErrorIs(t, m.Start(context.Background()), ErrSchedulerShutdownInProgress)
	require.NoError(t, m.Stop(context.Background()))
	require.NoError(t, m.Start(context.Background()))
	require.NoError(t, m.Stop(context.Background()))
}

func TestStateAuthorityAtomicFinalizationPairs(t *testing.T) {
	for _, tc := range []struct {
		name         string
		next         JobStatus
		execution    JobStatus
		recurring    bool
		badNext      bool
		wrongAttempt bool
		wrongStart   bool
		want         error
	}{
		{name: "completed with failed execution", next: JobStatusCompleted, execution: JobStatusFailed, want: ErrJobTransition},
		{name: "failed with completed execution", next: JobStatusFailed, execution: JobStatusCompleted, want: ErrJobTransition},
		{name: "cancelled with completed execution", next: JobStatusCancelled, execution: JobStatusCompleted, want: ErrJobTransition},
		{name: "cancelled with failed execution", next: JobStatusCancelled, execution: JobStatusFailed, want: ErrJobTransition},
		{name: "one shot cannot become pending", next: JobStatusPending, execution: JobStatusCompleted, want: ErrJobTransition},
		{name: "recurring cannot skip next occurrence", next: JobStatusPending, execution: JobStatusCompleted, recurring: true, badNext: true, want: ErrJobTransition},
		{name: "wrong attempt", next: JobStatusCompleted, execution: JobStatusCompleted, wrongAttempt: true, want: ErrJobTransition},
		{name: "wrong history start", next: JobStatusCompleted, execution: JobStatusCompleted, wrongStart: true, want: ErrExecutionNotFound},
		{name: "completed pair", next: JobStatusCompleted, execution: JobStatusCompleted},
		{name: "failed pair", next: JobStatusFailed, execution: JobStatusFailed},
		{name: "recurring completed pair", next: JobStatusPending, execution: JobStatusCompleted, recurring: true},
		{name: "recurring failed pair", next: JobStatusPending, execution: JobStatusFailed, recurring: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store := stateAuthorityHarness(t, 1)
			j := stateAuthorityDueJob(t, store, "pair", func(context.Context) error { return nil })
			if tc.recurring {
				j.IsRecurring = true
				j.Schedule = "* * * * *"
				require.NoError(t, store.UpdateJob(j))
			}
			snapshot, err := store.GetJob(j.ID)
			require.NoError(t, err)
			running, cancelCtx, claimed := s.beginJob(snapshot)
			require.True(t, claimed)
			require.NoError(t, cancelCtx.Err())
			t.Cleanup(func() { s.active[running.ID]() })
			start := time.Now()
			open := JobExecution{JobID: running.ID, AttemptID: running.AttemptID, StartTime: start, Status: string(JobStatusRunning)}
			require.NoError(t, store.AddJobExecution(open))
			end := start.Add(time.Millisecond)
			next := running
			next.Status = tc.next
			next.LastRun = &end
			next.UpdatedAt = end
			if tc.next == JobStatusPending {
				nr := end.Truncate(time.Minute).Add(time.Minute)
				if tc.badNext {
					nr = nr.Add(time.Minute)
				}
				next.NextRun = &nr
			}
			result := open
			result.Status = string(tc.execution)
			result.EndTime = end
			if tc.wrongAttempt {
				result.AttemptID = "wrong"
			}
			if tc.wrongStart {
				result.StartTime = start.Add(-time.Second)
			}
			_, err = store.FinalizeJobExecution(running.Revision, next, result)
			got, readErr := store.GetJob(j.ID)
			require.NoError(t, readErr)
			history, readErr := store.GetJobExecutions(j.ID)
			require.NoError(t, readErr)
			require.Len(t, history, 1)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				require.Equal(t, running.Revision, got.Revision)
				require.Equal(t, JobStatusRunning, got.Status)
				require.Equal(t, open, history[0])
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.next, got.Status)
				require.Equal(t, result, history[0])
			}
		})
	}
}

type stateAuthorityUnavailableCancellationRead struct {
	*MemoryJobStore
	writes atomic.Int32
}

func (s *stateAuthorityUnavailableCancellationRead) GetJob(string) (Job, error) {
	return Job{}, ErrJobNotFound
}

func (s *stateAuthorityUnavailableCancellationRead) FinalizeJobExecution(revision uint64, job Job, execution JobExecution) (Job, error) {
	s.writes.Add(1)
	return s.MemoryJobStore.FinalizeJobExecution(revision, job, execution)
}

func TestStateAuthorityCancellationReadbackError(t *testing.T) {
	s, store := stateAuthorityHarness(t, 1)
	unavailable := &stateAuthorityUnavailableCancellationRead{MemoryJobStore: store}
	require.ErrorIs(t, s.finishCancelledAtomic(unavailable, JobExecution{JobID: "unknown", AttemptID: "unknown"}), ErrJobNotFound)
	require.Zero(t, unavailable.writes.Load())
	require.ErrorIs(t, executeJobCallback(context.Background(), func(context.Context) error { panic("synthetic") }), ErrJobCallbackPanicked)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, executeJobCallback(ctx, func(context.Context) error { t.Fatal("cancelled callback executed"); return nil }), context.Canceled)
}

func TestStateAuthorityCronDrainOutlivesStopCaller(t *testing.T) {
	s := NewScheduler(NewMemoryJobStore(time.Hour), WithWorkerCount(1), WithCheckInterval(time.Hour), WithLogger(&mockLogger{}))
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce atomic.Bool
	entry, err := s.cronScheduler.AddFunc("@every 1s", func() {
		if enteredOnce.CompareAndSwap(false, true) {
			close(entered)
		}
		<-release
	})
	require.NoError(t, err)
	require.NoError(t, s.Start(context.Background()))
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Stop(stopCtx)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("cron callback did not enter")
	}
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, s.Stop(stopCtx), ErrSchedulerShutdownTimeout)
	require.ErrorIs(t, s.Start(context.Background()), ErrSchedulerShutdownTimeout)
	select {
	case <-s.stopDone:
		t.Fatal("cron drain receipt closed before callback actually exited")
	default:
	}
	close(release)
	select {
	case <-s.stopDone:
	case <-time.After(time.Second):
		t.Fatal("cron drain receipt did not close after callback exited")
	}
	s.cronScheduler.Remove(entry)
	require.NoError(t, s.Stop(context.Background()))
	require.NoError(t, s.Start(context.Background()))
}
