package scheduler

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

// Memory store errors
var (
	ErrJobAlreadyExists    = errors.New("job already exists")
	ErrJobRevisionConflict = errors.New("job revision conflict")
	ErrJobNotFound         = errors.New("job not found")
	ErrNoExecutionsFound   = errors.New("no executions found for job")
	ErrExecutionNotFound   = errors.New("execution not found")
)

// MemoryJobStore implements JobStore using in-memory storage
type MemoryJobStore struct {
	jobs            map[string]Job
	jobsMutex       sync.RWMutex
	nextRevision    uint64
	executions      map[string][]JobExecution
	executionsMutex sync.RWMutex
	retentionPeriod time.Duration
}

// NewMemoryJobStore creates a new memory job store
func NewMemoryJobStore(retentionPeriod time.Duration) *MemoryJobStore {
	return &MemoryJobStore{
		jobs:            make(map[string]Job),
		executions:      make(map[string][]JobExecution),
		retentionPeriod: retentionPeriod,
	}
}

// AddJob stores a new job
func (s *MemoryJobStore) AddJob(job Job) error {
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()

	// Check if job already exists
	if _, exists := s.jobs[job.ID]; exists {
		return fmt.Errorf("%w: %s", ErrJobAlreadyExists, job.ID)
	}

	s.putJob(job)
	return nil
}

// UpdateJob updates an existing job
func (s *MemoryJobStore) UpdateJob(job Job) error {
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()

	// Check if job exists
	if _, exists := s.jobs[job.ID]; !exists {
		return fmt.Errorf("%w: %s", ErrJobNotFound, job.ID)
	}

	s.putJob(job)
	return nil
}

// putJob assigns a fresh revision while the caller holds jobsMutex.
func (s *MemoryJobStore) putJob(job Job) Job {
	s.nextRevision++
	job.Revision = s.nextRevision
	s.jobs[job.ID] = cloneJob(job)
	return cloneJob(job)
}

func cloneJob(job Job) Job {
	if job.NextRun != nil {
		t := *job.NextRun
		job.NextRun = &t
	}
	if job.LastRun != nil {
		t := *job.LastRun
		job.LastRun = &t
	}
	return job
}

// CompareAndSwapJob implements the optional atomic job-state contract.
func (s *MemoryJobStore) CompareAndSwapJob(expectedRevision uint64, job Job) (Job, error) {
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()
	current, exists := s.jobs[job.ID]
	if !exists {
		return Job{}, ErrJobNotFound
	}
	if expectedRevision == 0 || current.Revision != expectedRevision {
		return Job{}, ErrJobRevisionConflict
	}
	if !validJobTransition(current.Status, job.Status) {
		return Job{}, ErrJobTransition
	}
	return s.putJob(job), nil
}

// FinalizeJobExecution updates both records under a single lock order.
func (s *MemoryJobStore) FinalizeJobExecution(expectedRevision uint64, job Job, execution JobExecution) (Job, error) {
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()
	current, exists := s.jobs[job.ID]
	if !exists {
		return Job{}, ErrJobNotFound
	}
	if expectedRevision == 0 || current.Revision != expectedRevision {
		return Job{}, ErrJobRevisionConflict
	}
	if execution.JobID != job.ID || execution.AttemptID == "" || execution.AttemptID != current.AttemptID ||
		job.AttemptID != current.AttemptID || execution.EndTime.IsZero() || execution.EndTime.Before(execution.StartTime) {
		return Job{}, ErrJobTransition
	}
	cancelled := current.Status == JobStatusCancelled && job.Status == JobStatusCancelled && execution.Status == string(JobStatusCancelled)
	if !cancelled && !validRunningFinalization(current, job, execution) {
		return Job{}, ErrJobTransition
	}
	s.executionsMutex.Lock()
	defer s.executionsMutex.Unlock()
	history, exists := s.executions[job.ID]
	if !exists {
		return Job{}, ErrNoExecutionsFound
	}
	for i, existing := range history {
		if existing.AttemptID != execution.AttemptID || !existing.StartTime.Equal(execution.StartTime) {
			continue
		}
		if existing.Status != string(JobStatusRunning) || !existing.EndTime.IsZero() {
			return Job{}, ErrJobRevisionConflict
		}
		history[i] = execution
		if cancelled {
			return cloneJob(current), nil
		}
		return s.putJob(job), nil
	}
	return Job{}, ErrExecutionNotFound
}

// validRunningFinalization validates the job state and history status as one
// transition. A recurrence may advance only to the schedule's next occurrence.
func validRunningFinalization(current, next Job, execution JobExecution) bool {
	if current.Status != JobStatusRunning || next.LastRun == nil || !next.LastRun.Equal(execution.EndTime) {
		return false
	}
	switch next.Status {
	case JobStatusCompleted, JobStatusFailed:
		return execution.Status == string(next.Status)
	case JobStatusPending:
		if !current.IsRecurring || !next.IsRecurring || current.Schedule != next.Schedule || next.NextRun == nil ||
			(execution.Status != string(JobStatusCompleted) && execution.Status != string(JobStatusFailed)) {
			return false
		}
		schedule, err := cron.ParseStandard(current.Schedule)
		return err == nil && next.NextRun.Equal(schedule.Next(execution.EndTime))
	case JobStatusRunning, JobStatusCancelled:
		// Cancellation changes authority through CAS first; its history
		// can then close without replacing the cancelled job.
		return false
	default:
		return false
	}
}

// GetJob retrieves a job by ID
func (s *MemoryJobStore) GetJob(jobID string) (Job, error) {
	s.jobsMutex.RLock()
	defer s.jobsMutex.RUnlock()

	job, exists := s.jobs[jobID]
	if !exists {
		return Job{}, fmt.Errorf("%w: %s", ErrJobNotFound, jobID)
	}

	return cloneJob(job), nil
}

// GetJobs returns all jobs
func (s *MemoryJobStore) GetJobs() ([]Job, error) {
	s.jobsMutex.RLock()
	defer s.jobsMutex.RUnlock()

	jobs := make([]Job, 0, len(s.jobs))
	for _, job := range s.jobs {
		jobs = append(jobs, cloneJob(job))
	}

	return jobs, nil
}

// GetPendingJobs returns all pending jobs
func (s *MemoryJobStore) GetPendingJobs() ([]Job, error) {
	s.jobsMutex.RLock()
	defer s.jobsMutex.RUnlock()

	pendingJobs := make([]Job, 0)
	for _, job := range s.jobs {
		if job.Status == JobStatusPending {
			pendingJobs = append(pendingJobs, cloneJob(job))
		}
	}

	return pendingJobs, nil
}

// GetDueJobs returns jobs that are due to run at or before the given time
func (s *MemoryJobStore) GetDueJobs(before time.Time) ([]Job, error) {
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()

	dueJobs := make([]Job, 0)
	for _, job := range s.jobs {
		if job.Status == JobStatusPending && job.NextRun != nil && !job.NextRun.After(before) {
			// Update status to prevent duplicate execution
			job.Status = JobStatusRunning
			job.UpdatedAt = time.Now()
			job = s.putJob(job)

			dueJobs = append(dueJobs, job)
		}
	}

	return dueJobs, nil
}

// DeleteJob removes a job
func (s *MemoryJobStore) DeleteJob(jobID string) error {
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()

	if _, exists := s.jobs[jobID]; !exists {
		return fmt.Errorf("%w: %s", ErrJobNotFound, jobID)
	}

	delete(s.jobs, jobID)
	return nil
}

// AddJobExecution records a job execution
func (s *MemoryJobStore) AddJobExecution(execution JobExecution) error {
	s.executionsMutex.Lock()
	defer s.executionsMutex.Unlock()

	if _, exists := s.executions[execution.JobID]; !exists {
		s.executions[execution.JobID] = make([]JobExecution, 0)
	}

	s.executions[execution.JobID] = append(s.executions[execution.JobID], execution)
	return nil
}

// UpdateJobExecution updates a job execution
func (s *MemoryJobStore) UpdateJobExecution(execution JobExecution) error {
	s.executionsMutex.Lock()
	defer s.executionsMutex.Unlock()
	return s.updateJobExecution(execution)
}

func (s *MemoryJobStore) updateJobExecution(execution JobExecution) error {
	executions, exists := s.executions[execution.JobID]
	if !exists {
		return fmt.Errorf("%w: %s", ErrNoExecutionsFound, execution.JobID)
	}

	// Find the execution by start time
	for i, exec := range executions {
		if execution.AttemptID != "" && exec.AttemptID == execution.AttemptID ||
			execution.AttemptID == "" && exec.StartTime.Equal(execution.StartTime) {
			executions[i] = execution
			s.executions[execution.JobID] = executions
			return nil
		}
	}

	return fmt.Errorf("%w: start time %v for job ID %s", ErrExecutionNotFound, execution.StartTime, execution.JobID)
}

// GetJobExecutions retrieves execution history for a job
func (s *MemoryJobStore) GetJobExecutions(jobID string) ([]JobExecution, error) {
	s.executionsMutex.RLock()
	defer s.executionsMutex.RUnlock()

	executions, exists := s.executions[jobID]
	if !exists {
		return []JobExecution{}, nil
	}

	// Return a copy to prevent modification of internal state
	result := make([]JobExecution, len(executions))
	copy(result, executions)
	return result, nil
}

// CleanupOldExecutions removes execution records older than retention period
func (s *MemoryJobStore) CleanupOldExecutions(before time.Time) error {
	s.executionsMutex.Lock()
	defer s.executionsMutex.Unlock()

	for jobID, executions := range s.executions {
		filtered := make([]JobExecution, 0, len(executions))
		for _, exec := range executions {
			if exec.StartTime.After(before) {
				filtered = append(filtered, exec)
			}
		}
		s.executions[jobID] = filtered
	}

	return nil
}

// LoadJobs loads jobs using the configured persistence handler
func (s *MemoryJobStore) LoadJobs(handler PersistenceHandler) ([]Job, error) {
	if handler == nil {
		return nil, nil
	}

	// Load jobs from handler
	jobs, err := handler.Load()
	if err != nil {
		return nil, fmt.Errorf("failed to load jobs from persistence handler: %w", err)
	}

	if len(jobs) == 0 {
		return nil, nil
	}

	// Load jobs into store
	s.jobsMutex.Lock()
	defer s.jobsMutex.Unlock()

	// Persisted revision watermarks must not collide with a pre-restart
	// snapshot for a restored ID.
	for _, job := range jobs {
		s.nextRevision = max(s.nextRevision, job.Revision)
	}
	for i, job := range jobs {
		// Skip if job already exists
		if _, exists := s.jobs[job.ID]; exists {
			continue
		}

		// A callback is not persisted. Running/unknown state cannot be
		// resumed implicitly, even by callers using the raw memory store.
		job.JobFunc = nil
		job = recoverStoredJob(job)
		jobs[i] = s.putJob(job)
	}

	return jobs, nil
}

// SaveJobs saves jobs using the configured persistence handler
func (s *MemoryJobStore) SaveJobs(jobs []Job, handler PersistenceHandler) error {
	if handler == nil {
		return nil // No persistence handler, nothing to do
	}

	// Save jobs using the handler
	err := handler.Save(jobs)
	if err != nil {
		return fmt.Errorf("failed to save jobs using persistence handler: %w", err)
	}

	return nil
}
