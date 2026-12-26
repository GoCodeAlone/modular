package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GoCodeAlone/modular"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
)

// Context key types to avoid collisions
type contextKey string

const (
	workerIDKey  contextKey = "worker_id"
	schedulerKey contextKey = "scheduler"
)

// Scheduler errors
var (
	ErrSchedulerShutdownTimeout    = errors.New("scheduler shutdown timed out")
	ErrSchedulerShutdownInProgress = errors.New("scheduler shutdown in progress")
	ErrJobInvalidSchedule          = errors.New("job must have either RunAt or Schedule specified")
	ErrRecurringJobNeedsSchedule   = errors.New("recurring jobs must have a Schedule")
	ErrJobIDRequired               = errors.New("job ID must be provided when resuming a job")
	ErrJobNoValidNextRunTime       = errors.New("job has no valid next run time")
	ErrRecurringJobIDRequired      = errors.New("job ID must be provided when resuming a recurring job")
	ErrJobMustBeRecurring          = errors.New("job must be recurring and have a schedule")
	ErrJobCallbackUnavailable      = errors.New("job callback unavailable; explicit rebind required")
	ErrJobCallbackPanicked         = errors.New("job callback panicked")
	ErrJobTransition               = errors.New("job state transition refused")
)

// JobFunc defines a function that can be executed as a job
type JobFunc func(ctx context.Context) error

// EventEmitter interface for emitting events from the scheduler
type EventEmitter interface {
	EmitEvent(ctx context.Context, event cloudevents.Event) error
}

// JobExecution records details about a single execution of a job
type JobExecution struct {
	JobID     string    `json:"jobId"`
	AttemptID string    `json:"attemptId,omitempty"`
	StartTime time.Time `json:"startTime"`
	EndTime   time.Time `json:"endTime,omitempty"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
}

// Job represents a scheduled job
type Job struct {
	ID          string     `json:"id"`
	Revision    uint64     `json:"revision,omitempty"`
	AttemptID   string     `json:"attemptId,omitempty"`
	LastError   string     `json:"lastError,omitempty"`
	Name        string     `json:"name"`
	Schedule    string     `json:"schedule,omitempty"`
	RunAt       time.Time  `json:"runAt,omitempty"`
	IsRecurring bool       `json:"isRecurring"`
	JobFunc     JobFunc    `json:"-"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	Status      JobStatus  `json:"status"`
	LastRun     *time.Time `json:"lastRun,omitempty"`
	NextRun     *time.Time `json:"nextRun,omitempty"`
}

// JobStatus represents the status of a job
type JobStatus string

const (
	// JobStatusPending indicates a job is waiting to be executed
	JobStatusPending JobStatus = "pending"
	// JobStatusRunning indicates a job is currently executing
	JobStatusRunning JobStatus = "running"
	// JobStatusCompleted indicates a job has completed successfully
	JobStatusCompleted JobStatus = "completed"
	// JobStatusFailed indicates a job has failed
	JobStatusFailed JobStatus = "failed"
	// JobStatusCancelled indicates a job has been cancelled
	JobStatusCancelled JobStatus = "cancelled"
)

// validJobTransition is the scheduler's closed lifecycle graph. Administrative
// recovery is explicit failed→pending; cancelled and completed are terminal.
func validJobTransition(from, to JobStatus) bool {
	switch from {
	case JobStatusPending:
		return to == JobStatusPending || to == JobStatusRunning || to == JobStatusCancelled
	case JobStatusRunning:
		return to == JobStatusCompleted || to == JobStatusFailed || to == JobStatusCancelled || to == JobStatusPending
	case JobStatusFailed:
		return to == JobStatusPending
	case JobStatusCompleted, JobStatusCancelled:
		return false
	default:
		return false
	}
}

// recoverStoredJob preserves terminal states and refuses automatic replay of
// an interrupted or unrecognized persisted occurrence.
func recoverStoredJob(job Job) Job {
	switch job.Status {
	case JobStatusPending, JobStatusCompleted, JobStatusFailed, JobStatusCancelled:
		return job
	case JobStatusRunning:
		job.LastError = "interrupted attempt; outcome unknown; explicit rebind required"
	default:
		job.LastError = "unknown persisted job status; explicit rebind required"
	}
	job.Status = JobStatusFailed
	job.UpdatedAt = time.Now()
	return job
}

// Scheduler handles scheduling and executing jobs
type Scheduler struct {
	jobStore       JobStore
	workerCount    int
	queueSize      int
	checkInterval  time.Duration
	logger         modular.Logger
	eventEmitter   EventEmitter
	jobQueue       chan Job
	cronScheduler  *cron.Cron
	cronEntries    map[string]cron.EntryID
	entryMutex     sync.RWMutex
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	isStarted      atomic.Bool
	schedulerMutex sync.Mutex
	stopDone       <-chan struct{}
	stateMu        sync.Mutex // serializes this scheduler's queue, claims and cancellation
	queued         map[string]bool
	active         map[string]context.CancelFunc
}

// debugEnabled returns true when SCHEDULER_DEBUG env var is set to a non-empty value
func debugEnabled() bool { return os.Getenv("SCHEDULER_DEBUG") != "" }

// dbg prints verbose scheduler debugging information when SCHEDULER_DEBUG is set
func dbg(format string, args ...interface{}) {
	if !debugEnabled() {
		return
	}
	ts := time.Now().Format(time.RFC3339Nano)
	// Render the message first to avoid placeholder issues
	msg := fmt.Sprintf(format, args...)
	fmt.Printf("[SCHEDULER_DEBUG %s] %s\n", ts, msg)
}

// SchedulerOption defines a function that can configure a scheduler
type SchedulerOption func(*Scheduler)

// WithWorkerCount sets the number of workers
func WithWorkerCount(count int) SchedulerOption {
	return func(s *Scheduler) {
		if count > 0 {
			s.workerCount = count
		}
	}
}

// WithQueueSize sets the job queue size
func WithQueueSize(size int) SchedulerOption {
	return func(s *Scheduler) {
		if size > 0 {
			s.queueSize = size
		}
	}
}

// WithCheckInterval sets how often to check for scheduled jobs
func WithCheckInterval(interval time.Duration) SchedulerOption {
	return func(s *Scheduler) {
		if interval > 0 {
			s.checkInterval = interval
		}
	}
}

// WithLogger sets the logger
func WithLogger(logger modular.Logger) SchedulerOption {
	return func(s *Scheduler) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// WithEventEmitter sets the event emitter
func WithEventEmitter(emitter EventEmitter) SchedulerOption {
	return func(s *Scheduler) {
		s.eventEmitter = emitter
	}
}

// NewScheduler creates a new scheduler
func NewScheduler(jobStore JobStore, opts ...SchedulerOption) *Scheduler {
	s := &Scheduler{
		jobStore:      jobStore,
		workerCount:   5, // Default
		queueSize:     100,
		checkInterval: time.Second,
		cronEntries:   make(map[string]cron.EntryID),
		queued:        make(map[string]bool),
		active:        make(map[string]context.CancelFunc),
	}

	// Apply options
	for _, opt := range opts {
		opt(s)
	}

	// Create cron scheduler
	s.cronScheduler = cron.New()

	return s
}

// Start starts the scheduler
func (s *Scheduler) Start(ctx context.Context) error {
	s.schedulerMutex.Lock()
	defer s.schedulerMutex.Unlock()

	if s.isStarted.Load() {
		if s.ctx.Err() == nil {
			return nil
		}
		// A timeout does not transfer ownership to a new generation.
		select {
		case <-s.stopDone:
			s.isStarted.Store(false)
		default:
			return ErrSchedulerShutdownTimeout
		}
	}
	s.stopDone = nil

	if s.logger != nil {
		s.logger.Info("Starting scheduler", "workers", s.workerCount, "queueSize", s.queueSize)
	}

	s.stateMu.Lock()
	s.ctx, s.cancel = context.WithCancel(ctx) //nolint:gosec // G118: cancel is stored in s.cancel and called in Stop()
	s.jobQueue = make(chan Job, s.queueSize)
	s.queued = make(map[string]bool)
	s.stateMu.Unlock()

	// Start worker goroutines
	for i := 0; i < s.workerCount; i++ {
		s.wg.Add(1)
		//nolint:contextcheck,gosec // Context is passed through s.ctx field; workers use s.ctx
		go s.worker(i)

		// Emit worker started event
		s.emitEvent(context.WithValue(ctx, workerIDKey, i), EventTypeWorkerStarted, map[string]interface{}{
			"worker_id":     i,
			"total_workers": s.workerCount,
		})
	}

	// Start cron scheduler
	s.cronScheduler.Start()

	// Start job dispatcher (explicit Add/go because dispatchPendingJobs manages Done)
	s.wg.Add(1)
	go s.dispatchPendingJobs()

	// Immediately check for due jobs (e.g., recovered from persistence) so execution resumes promptly
	dbg("Start: running initial due-jobs dispatch (checkInterval=%s)", s.checkInterval.String())
	s.checkAndDispatchJobs()

	s.isStarted.Store(true)

	// Emit scheduler started event
	s.emitEvent(context.WithValue(ctx, schedulerKey, "started"), EventTypeSchedulerStarted, map[string]interface{}{
		"worker_count":   s.workerCount,
		"queue_size":     s.queueSize,
		"check_interval": s.checkInterval.String(),
	})

	return nil
}

// beginStopGeneration creates the scheduler-owned drain receipt. Unlike the
// caller's Stop context, cron's completion and the worker wait group must
// remain authoritative after a caller times out and retries Stop.
func (s *Scheduler) beginStopGeneration() <-chan struct{} {
	if s.cancel != nil {
		s.cancel()
	}
	cronDone := s.cronScheduler.Stop().Done()
	done := make(chan struct{})
	go func() {
		<-cronDone
		s.wg.Wait()
		close(done)
	}()
	return done
}

// Stop stops the scheduler
func (s *Scheduler) Stop(ctx context.Context) error {
	s.schedulerMutex.Lock()
	defer s.schedulerMutex.Unlock()

	if !s.isStarted.Load() {
		return nil
	}

	if s.logger != nil {
		s.logger.Info("Stopping scheduler")
	}

	if s.stopDone == nil {
		s.stopDone = s.beginStopGeneration()
	}
	// Both cron callbacks and workers must finish before a new generation
	// can replace the context or queue. A timed-out stop remains stopping.
	select {
	case <-s.stopDone:
	case <-ctx.Done():
		return ErrSchedulerShutdownTimeout
	}

	s.isStarted.Store(false)

	// Emit scheduler stopped event
	s.emitEvent(context.WithValue(ctx, schedulerKey, "stopped"), EventTypeSchedulerStopped, map[string]interface{}{
		"worker_count": s.workerCount,
	})

	return nil
}

// worker processes jobs from the queue
func (s *Scheduler) worker(id int) {
	defer s.wg.Done()

	if s.logger != nil {
		s.logger.Debug("Starting worker", "id", id)
	}

	for {
		select {
		case <-s.ctx.Done():
			if s.logger != nil {
				s.logger.Debug("Worker stopping", "id", id)
			}

			// Emit worker stopped event
			s.emitEvent(context.Background(), EventTypeWorkerStopped, map[string]interface{}{
				"worker_id": id,
			})

			return
		case job := <-s.jobQueue:
			dbg("Worker %d: picked job id=%s name=%s nextRun=%v status=%s", id, job.ID, job.Name, job.NextRun, job.Status)
			// Emit worker busy event
			s.emitEvent(context.Background(), EventTypeWorkerBusy, map[string]interface{}{
				"worker_id": id,
				"job_id":    job.ID,
				"job_name":  job.Name,
			})

			s.executeJob(job)

			// Emit worker idle event
			s.emitEvent(context.Background(), EventTypeWorkerIdle, map[string]interface{}{
				"worker_id": id,
			})
			dbg("Worker %d: completed job id=%s", id, job.ID)
		}
	}
}

// replaceJob uses store CAS where available. The legacy fallback is serialized
// by stateMu and supports only one scheduler owning the store.
func (s *Scheduler) replaceJob(current, next Job) (Job, error) {
	if !validJobTransition(current.Status, next.Status) {
		return Job{}, ErrJobTransition
	}
	if atomicStore, ok := s.jobStore.(AtomicJobStore); ok {
		updated, err := atomicStore.CompareAndSwapJob(current.Revision, next)
		if err != nil {
			return Job{}, fmt.Errorf("compare and swap job: %w", err)
		}
		return updated, nil
	}
	next.Revision = current.Revision + 1
	if err := s.jobStore.UpdateJob(next); err != nil {
		return Job{}, fmt.Errorf("update legacy job: %w", err)
	}
	// Legacy serializers may not persist the new Revision field. Observe the
	// actual stored record rather than assuming this optional field survived.
	stored, err := s.jobStore.GetJob(next.ID)
	if err != nil {
		return Job{}, fmt.Errorf("read back legacy job: %w", err)
	}
	if stored.Status != next.Status {
		return Job{}, ErrJobRevisionConflict
	}
	return stored, nil
}

func (s *Scheduler) beginJob(snapshot Job) (Job, context.Context, bool) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	delete(s.queued, snapshot.ID)
	if s.ctx == nil || s.ctx.Err() != nil {
		return Job{}, nil, false
	}
	current, err := s.jobStore.GetJob(snapshot.ID)
	if err != nil || current.Status != JobStatusPending || current.Revision != snapshot.Revision ||
		!current.UpdatedAt.Equal(snapshot.UpdatedAt) || current.NextRun == nil || current.NextRun.After(time.Now()) {
		return Job{}, nil, false
	}
	if _, running := s.active[current.ID]; running {
		return Job{}, nil, false
	}
	next := current
	next.Status = JobStatusRunning
	next.AttemptID = uuid.NewString()
	next.UpdatedAt = time.Now()
	next.LastError = ""
	job, err := s.replaceJob(current, next)
	if err != nil {
		if s.logger != nil && !errors.Is(err, ErrJobRevisionConflict) {
			s.logger.Warn("Failed to claim job", "jobID", current.ID, "error", err)
		}
		return Job{}, nil, false
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.active[job.ID] = cancel
	return job, ctx, true
}

func executeJobCallback(ctx context.Context, fn JobFunc) (err error) {
	defer func() {
		if recover() != nil {
			err = ErrJobCallbackPanicked
		}
	}()
	if fn == nil {
		return ErrJobCallbackUnavailable
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("job context ended before callback: %w", err)
	}
	if err := fn(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("job context ended during callback: %w", err)
	}
	return nil
}

// observedFinalization accepts a lost acknowledgement only when the stored
// job and its exact attempt history independently corroborate the transition.
// Never modify record contents while deciding whether an ambiguous write won.
func (s *Scheduler) observedFinalization(before, next Job, execution JobExecution) bool {
	latest, err := s.jobStore.GetJob(before.ID)
	if err != nil || latest.Revision <= before.Revision || latest.AttemptID != execution.AttemptID ||
		latest.Status != next.Status || latest.LastRun == nil || !latest.LastRun.Equal(execution.EndTime) {
		return false
	}
	history, err := s.jobStore.GetJobExecutions(before.ID)
	if err != nil {
		return false
	}
	for _, actual := range history {
		if actual.AttemptID == execution.AttemptID && actual.StartTime.Equal(execution.StartTime) &&
			actual.EndTime.Equal(execution.EndTime) && actual.Status == execution.Status && actual.Error == execution.Error {
			return true
		}
	}
	return false
}

// finishCancelledAtomic records a cancellation only against an exact current
// revision and matching open execution. Already finalized history is immutable.
func (s *Scheduler) finishCancelledAtomic(store AtomicJobStore, execution JobExecution) error {
	current, err := store.GetJob(execution.JobID)
	if err != nil {
		return fmt.Errorf("read cancellation authority: %w", err)
	}
	if current.Status != JobStatusCancelled || current.AttemptID != execution.AttemptID {
		return nil
	}
	history, err := store.GetJobExecutions(execution.JobID)
	if err != nil {
		return fmt.Errorf("read cancellation execution history: %w", err)
	}
	for _, existing := range history {
		if existing.AttemptID == execution.AttemptID && existing.StartTime.Equal(execution.StartTime) && existing.Status == string(JobStatusRunning) {
			execution.Status = string(JobStatusCancelled)
			if _, err := store.FinalizeJobExecution(current.Revision, current, execution); err != nil {
				return fmt.Errorf("finalize cancelled execution: %w", err)
			}
			return nil
		}
	}
	return nil
}

// matchesRunningAttempt checks the current state against the exact claimed
// revision and attempt, not just the reusable job ID.
func matchesRunningAttempt(current, claimed Job) bool {
	return current.ID == claimed.ID && current.Status == JobStatusRunning &&
		current.Revision == claimed.Revision && current.AttemptID == claimed.AttemptID &&
		current.UpdatedAt.Equal(claimed.UpdatedAt)
}

// executeJob runs only a freshly claimed occurrence, never a stale queue copy.
func (s *Scheduler) executeJob(snapshot Job) {
	job, ctx, claimed := s.beginJob(snapshot)
	if !claimed {
		return
	}
	execution := JobExecution{JobID: job.ID, AttemptID: job.AttemptID, StartTime: time.Now(), Status: string(JobStatusRunning)}
	recordErr := s.jobStore.AddJobExecution(execution)
	if recordErr == nil {
		s.emitEvent(context.Background(), EventTypeJobStarted, map[string]interface{}{
			"job_id": job.ID, "job_name": job.Name, "start_time": execution.StartTime.Format(time.RFC3339),
		})
	}
	err := recordErr
	// History recording and start event emission are separate operations from
	// the claim. A competing scheduler may cancel during either. For an atomic
	// store, re-read the authoritative occurrence immediately before invoking
	// the callback. An unreadable or changed claim must not cause a replay or
	// guessed outcome; leave its open history for reconciliation, except when
	// the existing exact cancellation finalizer can close it.
	admissionDenied := false
	if err == nil {
		if atomicStore, ok := s.jobStore.(AtomicJobStore); ok {
			current, readErr := atomicStore.GetJob(job.ID)
			if readErr != nil || !matchesRunningAttempt(current, job) {
				admissionDenied = true
				err = ErrJobRevisionConflict
				if s.logger != nil {
					s.logger.Warn("Could not verify claim before callback", "jobID", job.ID)
				}
			}
		}
		if !admissionDenied {
			err = executeJobCallback(ctx, job.JobFunc)
		}
	}
	execution.EndTime = time.Now()
	execution.Status = string(JobStatusCompleted)
	if err != nil {
		execution.Status = string(JobStatusFailed)
		execution.Error = err.Error()
	}

	s.stateMu.Lock()
	interrupted := ctx.Err() != nil
	if interrupted && err == nil {
		err = ctx.Err()
		execution.Status = string(JobStatusFailed)
		execution.Error = err.Error()
	}
	if cancel := s.active[job.ID]; cancel != nil {
		cancel()
		delete(s.active, job.ID)
	}
	current, readErr := s.jobStore.GetJob(job.ID)
	committed := false
	ownsAttempt := !admissionDenied && readErr == nil && matchesRunningAttempt(current, job)
	if readErr == nil && current.Status == JobStatusCancelled && current.AttemptID == job.AttemptID {
		execution.Status = string(JobStatusCancelled)
	} else if !ownsAttempt {
		execution.Status = string(JobStatusFailed)
		execution.Error = "attempt authority changed; outcome unknown"
	}
	var historyErr error
	atomicStore, atomicOK := s.jobStore.(AtomicJobStore)
	if ownsAttempt {
		next := current
		next.LastRun = &execution.EndTime
		next.UpdatedAt = execution.EndTime
		next.Status = JobStatus(execution.Status)
		next.LastError = execution.Error
		if job.IsRecurring && job.JobFunc != nil && !interrupted && recordErr == nil {
			if schedule, parseErr := cron.ParseStandard(job.Schedule); parseErr == nil {
				nextRun := schedule.Next(execution.EndTime)
				next.NextRun = &nextRun
				next.Status = JobStatusPending
			}
		}
		var writeErr error
		if recordErr == nil && atomicOK {
			_, writeErr = atomicStore.FinalizeJobExecution(current.Revision, next, execution)
			if writeErr != nil && s.observedFinalization(current, next, execution) {
				// Exact authoritative readback proves the transaction committed.
				writeErr = nil
			} else if errors.Is(writeErr, ErrExecutionNotFound) || errors.Is(writeErr, ErrNoExecutionsFound) {
				// These typed refusals establish that no history was available.
				// Fail only by CAS against the original running revision.
				err = fmt.Errorf("recording job outcome: %w", writeErr)
				next.Status = JobStatusFailed
				next.LastError = err.Error()
				_, writeErr = s.replaceJob(current, next)
			}
		} else {
			// Legacy stores have only single-scheduler serialization, not
			// atomic cross-record finalization or cross-process authority.
			if recordErr == nil {
				historyErr = s.jobStore.UpdateJobExecution(execution)
			}
			if historyErr != nil {
				err = fmt.Errorf("recording job outcome: %w", historyErr)
				next.Status = JobStatusFailed
				next.LastError = err.Error()
			}
			_, writeErr = s.replaceJob(current, next)
		}
		committed = writeErr == nil
		if writeErr != nil {
			if s.logger != nil {
				s.logger.Warn("Failed to finalize claimed job", "jobID", job.ID, "error", writeErr)
			}
			// An ambiguous write or changed authority never authorizes an
			// unconditional execution-history overwrite.
			if recordErr == nil && atomicOK {
				historyErr = s.finishCancelledAtomic(atomicStore, execution)
			}
		}
	} else if recordErr == nil {
		if atomicOK {
			historyErr = s.finishCancelledAtomic(atomicStore, execution)
		} else {
			historyErr = s.jobStore.UpdateJobExecution(execution)
		}
	}

	if historyErr != nil && s.logger != nil {
		s.logger.Warn("Failed to update job execution", "jobID", job.ID, "error", historyErr)
	}

	s.stateMu.Unlock()

	if !committed {
		return
	}
	if err != nil {
		s.emitEvent(context.Background(), EventTypeJobFailed, map[string]interface{}{
			"job_id": job.ID, "job_name": job.Name, "error": err.Error(), "end_time": execution.EndTime.Format(time.RFC3339),
		})
	} else {
		s.emitEvent(context.Background(), EventTypeJobCompleted, map[string]interface{}{
			"job_id": job.ID, "job_name": job.Name, "end_time": execution.EndTime.Format(time.RFC3339),
			"duration": execution.EndTime.Sub(execution.StartTime).String(),
		})
	}
}

// dispatchPendingJobs checks for and dispatches pending jobs
func (s *Scheduler) dispatchPendingJobs() {
	defer s.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			if s.logger != nil {
				s.logger.Error("panic recovered in scheduler job dispatcher", "error", r)
			}
		}
	}()

	ticker := time.NewTicker(s.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.checkAndDispatchJobs()
		}
	}
}

// emitEvent is a helper method to emit events from the scheduler
func (s *Scheduler) emitEvent(ctx context.Context, eventType string, data map[string]interface{}) {
	if s.eventEmitter != nil {
		event := modular.NewCloudEvent(eventType, "scheduler-service", data, nil)
		if err := s.eventEmitter.EmitEvent(ctx, event); err != nil {
			if s.logger != nil {
				s.logger.Warn("Failed to emit scheduler event", "eventType", eventType, "error", err)
			}
		}
	}
}

// checkAndDispatchJobs queues only work that fits. Durable state remains
// pending until a worker claims the occurrence, so a saturated or discarded
// in-memory queue cannot strand an unstarted job as running.
func (s *Scheduler) checkAndDispatchJobs() {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	pending, err := s.jobStore.GetPendingJobs()
	if err != nil {
		if s.logger != nil {
			s.logger.Error("Failed to get pending jobs", "error", err)
		}
		return
	}
	now := time.Now()
	for _, job := range pending {
		if job.NextRun == nil || job.NextRun.After(now) || s.queued[job.ID] {
			continue
		}
		select {
		case s.jobQueue <- job:
			s.queued[job.ID] = true
		default:
			return
		}
	}
}

// ScheduleJob schedules a new job
func (s *Scheduler) ScheduleJob(job Job) (string, error) {
	// Generate ID if not provided
	if job.ID == "" {
		job.ID = uuid.New().String()
	}

	// Set default values
	now := time.Now()
	job.CreatedAt = now
	job.UpdatedAt = now
	job.Status = JobStatusPending
	job.AttemptID = ""
	job.LastError = ""

	// Validate job has either run time or schedule
	if job.RunAt.IsZero() && job.Schedule == "" {
		return "", ErrJobInvalidSchedule
	}

	// For recurring jobs, calculate next run time
	if job.IsRecurring {
		if job.Schedule == "" {
			return "", ErrRecurringJobNeedsSchedule
		}

		// Parse cron expression to verify and get next run
		schedule, err := cron.ParseStandard(job.Schedule)
		if err != nil {
			return "", fmt.Errorf("invalid cron expression '%s': %w", job.Schedule, err)
		}
		next := schedule.Next(now)
		job.NextRun = &next
	} else {
		job.NextRun = &job.RunAt
	}

	// Store the job
	err := s.jobStore.AddJob(job)
	if err != nil {
		return "", fmt.Errorf("failed to add job to store: %w", err)
	}

	// Register with cron if recurring
	if job.IsRecurring && s.isStarted.Load() {
		s.registerWithCron(job)
	}

	return job.ID, nil
}

// registerWithCron registers a recurring job with the cron scheduler
func (s *Scheduler) registerWithCron(job Job) {
	s.entryMutex.Lock()
	defer s.entryMutex.Unlock()

	// Remove any existing entry
	if entryID, exists := s.cronEntries[job.ID]; exists {
		s.cronScheduler.Remove(entryID)
		delete(s.cronEntries, job.ID)
	}

	// Add to cron scheduler
	entryID, err := s.cronScheduler.AddFunc(job.Schedule, s.checkAndDispatchJobs)

	if err == nil {
		s.cronEntries[job.ID] = entryID
	} else if s.logger != nil {
		s.logger.Error("Failed to add job to cron scheduler", "id", job.ID, "error", err)
	}
}

// ScheduleRecurring schedules a recurring job using a cron expression
func (s *Scheduler) ScheduleRecurring(name string, cronExpr string, jobFunc JobFunc) (string, error) {
	job := Job{
		Name:        name,
		Schedule:    cronExpr,
		IsRecurring: true,
		JobFunc:     jobFunc,
	}
	return s.ScheduleJob(job)
}

// CancelJob cancels a scheduled job
func (s *Scheduler) CancelJob(jobID string) error {
	s.stateMu.Lock()
	job, err := s.jobStore.GetJob(jobID)
	if err != nil {
		s.stateMu.Unlock()
		return fmt.Errorf("failed to get job for cancellation: %w", err)
	}
	if job.Status == JobStatusCancelled {
		s.stateMu.Unlock()
		return nil
	}
	if job.Status != JobStatusPending && job.Status != JobStatusRunning {
		s.stateMu.Unlock()
		return ErrJobTransition
	}
	next := job
	next.Status = JobStatusCancelled
	next.UpdatedAt = time.Now()
	_, err = s.replaceJob(job, next)
	if err == nil {
		if cancel := s.active[jobID]; cancel != nil {
			cancel()
		}
	}
	s.stateMu.Unlock()
	if err != nil {
		return fmt.Errorf("failed to update job status to cancelled: %w", err)
	}

	// Remove from cron if it's recurring
	if job.IsRecurring {
		s.entryMutex.Lock()
		if entryID, exists := s.cronEntries[jobID]; exists {
			s.cronScheduler.Remove(entryID)
			delete(s.cronEntries, jobID)
		}
		s.entryMutex.Unlock()
	}

	// Emit job cancelled event
	s.emitEvent(context.Background(), EventTypeJobCancelled, map[string]interface{}{
		"job_id":       job.ID,
		"job_name":     job.Name,
		"cancelled_at": time.Now().Format(time.RFC3339),
	})

	return nil
}

// GetJob returns information about a scheduled job
func (s *Scheduler) GetJob(jobID string) (Job, error) {
	job, err := s.jobStore.GetJob(jobID)
	if err != nil {
		return Job{}, fmt.Errorf("failed to get job: %w", err)
	}
	return job, nil
}

// ListJobs returns a list of all scheduled jobs
func (s *Scheduler) ListJobs() ([]Job, error) {
	jobs, err := s.jobStore.GetJobs()
	if err != nil {
		return nil, fmt.Errorf("failed to list jobs: %w", err)
	}
	return jobs, nil
}

// GetJobHistory returns the execution history for a job
func (s *Scheduler) GetJobHistory(jobID string) ([]JobExecution, error) {
	history, err := s.jobStore.GetJobExecutions(jobID)
	if err != nil {
		return nil, fmt.Errorf("failed to get job history: %w", err)
	}
	return history, nil
}

// ResumeJob resumes a persisted job
func (s *Scheduler) ResumeJob(job Job) (string, error) {
	if job.ID == "" {
		return "", ErrJobIDRequired
	}
	if job.JobFunc == nil {
		return "", ErrJobCallbackUnavailable
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	current, err := s.jobStore.GetJob(job.ID)
	if err != nil {
		return "", fmt.Errorf("read job for resume: %w", err)
	}
	if current.Status != JobStatusPending && current.Status != JobStatusFailed {
		return "", ErrJobTransition
	}
	if job.Revision != 0 && current.Revision != job.Revision {
		return "", ErrJobRevisionConflict
	}

	// Set status to pending
	job.Status = JobStatusPending
	job.AttemptID = ""
	job.LastError = ""
	job.UpdatedAt = time.Now()

	// Validate the job has a next run time
	if job.NextRun == nil {
		// If no next run is set, use the original RunAt time if it's in the future
		if !job.RunAt.IsZero() && job.RunAt.After(time.Now()) {
			job.NextRun = &job.RunAt
		} else {
			// Otherwise, job can't be resumed (would run immediately)
			return "", ErrJobNoValidNextRunTime
		}
	}

	// Store the job
	_, err = s.replaceJob(current, job)
	if err != nil {
		return "", fmt.Errorf("failed to update job for resume: %w", err)
	}

	return job.ID, nil
}

// ResumeRecurringJob resumes a persisted recurring job, registering it with the cron scheduler
func (s *Scheduler) ResumeRecurringJob(job Job) (string, error) {
	if job.ID == "" {
		return "", ErrRecurringJobIDRequired
	}

	if !job.IsRecurring || job.Schedule == "" {
		return "", ErrJobMustBeRecurring
	}
	if job.JobFunc == nil {
		return "", ErrJobCallbackUnavailable
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	current, err := s.jobStore.GetJob(job.ID)
	if err != nil {
		return "", fmt.Errorf("read job for resume: %w", err)
	}
	if current.Status != JobStatusPending && current.Status != JobStatusFailed {
		return "", ErrJobTransition
	}
	if job.Revision != 0 && current.Revision != job.Revision {
		return "", ErrJobRevisionConflict
	}

	// Set status to pending
	job.Status = JobStatusPending
	job.AttemptID = ""
	job.LastError = ""
	job.UpdatedAt = time.Now()

	// Calculate next run time
	schedule, err := cron.ParseStandard(job.Schedule)
	if err != nil {
		return "", fmt.Errorf("invalid cron expression '%s': %w", job.Schedule, err)
	}

	next := schedule.Next(time.Now())
	job.NextRun = &next

	// Store the job
	_, err = s.replaceJob(current, job)
	if err != nil {
		return "", fmt.Errorf("failed to update job for reschedule: %w", err)
	}

	// Register with cron if running
	if s.isStarted.Load() {
		s.registerWithCron(job)
	}

	return job.ID, nil
}
