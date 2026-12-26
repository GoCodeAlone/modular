package scheduler

import (
	"time"
)

// JobStore defines the interface for job storage implementations
type JobStore interface {
	// AddJob stores a new job
	AddJob(job Job) error

	// UpdateJob updates an existing job
	UpdateJob(job Job) error

	// GetJob retrieves a job by ID
	GetJob(jobID string) (Job, error)

	// GetJobs returns all jobs
	GetJobs() ([]Job, error)

	// GetPendingJobs returns all pending jobs
	GetPendingJobs() ([]Job, error)

	// GetDueJobs returns jobs that are due to run at or before the given time
	GetDueJobs(before time.Time) ([]Job, error)

	// DeleteJob removes a job
	DeleteJob(jobID string) error

	// AddJobExecution records a job execution
	AddJobExecution(execution JobExecution) error

	// UpdateJobExecution updates a job execution
	UpdateJobExecution(execution JobExecution) error

	// GetJobExecutions retrieves execution history for a job
	GetJobExecutions(jobID string) ([]JobExecution, error)

	// CleanupOldExecutions removes execution records older than retention period
	CleanupOldExecutions(before time.Time) error
}

// AtomicJobStore is an optional extension for stores shared by schedulers.
// CompareAndSwapJob replaces the expected revision atomically and returns a
// fresh revision. Implementations must never reuse a revision for the same ID,
// including after deletion and recreation.
type AtomicJobStore interface {
	JobStore
	CompareAndSwapJob(expectedRevision uint64, job Job) (Job, error)
	// FinalizeJobExecution commits an owned job transition and its open execution
	// record together. Completed/failed job status must match execution status.
	// A recurring job may advance to its exact next scheduled occurrence.
	// A cancelled job may close only its matching open execution without
	// changing the job. Terminal history is immutable.
	// ErrExecutionNotFound or ErrNoExecutionsFound are definite no-write
	// refusals; other errors may be ambiguous and require read-only recovery.
	FinalizeJobExecution(expectedRevision uint64, job Job, execution JobExecution) (Job, error)
}

// PersistableJobStore extends JobStore with configurable persistence capabilities
type PersistableJobStore interface {
	JobStore

	// LoadJobs loads jobs using the configured persistence handler
	LoadJobs(handler PersistenceHandler) ([]Job, error)

	// SaveJobs saves jobs using the configured persistence handler
	SaveJobs(jobs []Job, handler PersistenceHandler) error
}
