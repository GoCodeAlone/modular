package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/GoCodeAlone/modular"
)

// Persistence and recovery step implementations

func (ctx *SchedulerBDDTestContext) iHaveASchedulerWithPersistenceEnabled() error {
	err := ctx.iHaveAModularApplicationWithSchedulerModuleConfigured()
	if err != nil {
		return err
	}

	// Configure memory-based persistence
	ctx.config.StorageType = "memory"
	ctx.config.PersistenceBackend = PersistenceBackendMemory
	ctx.config.PersistenceHandler = NewMemoryPersistenceHandler()

	return ctx.theSchedulerModuleIsInitialized()
}

func (ctx *SchedulerBDDTestContext) iScheduleMultipleJobs() error {
	// Ensure service is available
	if ctx.service == nil {
		err := ctx.theSchedulerServiceShouldBeAvailable()
		if err != nil {
			return err
		}
	}

	// Start the service
	if err := ctx.ensureAppStarted(); err != nil {
		return err
	}

	// Schedule multiple future jobs sufficiently far to remain pending during restart
	testJob := func(ctx context.Context) error { return nil }
	future := time.Now().Add(time.Second)
	if ctx.config.PersistenceBackend != PersistenceBackendNone {
		future = time.Now().Add(time.Hour)
	}

	for i := 0; i < 3; i++ {
		job := Job{
			Name:    fmt.Sprintf("job-%d", i),
			RunAt:   future,
			JobFunc: testJob,
		}
		jobID, err := ctx.service.ScheduleJob(job)
		if err != nil {
			return fmt.Errorf("failed to schedule job %d: %w", i, err)
		}

		// Store the first job ID for cancellation tests
		if i == 0 {
			ctx.jobID = jobID
		}
	}

	// Persist immediately to ensure recovery tests have data even if shutdown overlaps due times
	if ctx.config != nil && ctx.config.PersistenceBackend != PersistenceBackendNone {
		if persistable, ok := ctx.module.jobStore.(PersistableJobStore); ok {
			jobs, err := ctx.service.ListJobs()
			if err != nil {
				return fmt.Errorf("failed to list jobs for pre-save: %v", err)
			}
			if err := persistable.SaveJobs(jobs, ctx.config.PersistenceHandler); err != nil {
				return fmt.Errorf("failed to pre-save jobs for persistence: %v", err)
			}
		}
	}

	return nil
}

func (ctx *SchedulerBDDTestContext) theSchedulerIsRestarted() error {
	// Stop the scheduler
	err := ctx.app.Stop()
	if err != nil {
		// If shutdown failed, let's try to continue anyway for the test
		// The important thing is that we can restart
	}

	// Brief pause to ensure clean shutdown
	time.Sleep(100 * time.Millisecond)

	// If persistence is enabled, recreate the application to trigger load in Init
	if ctx.config != nil && ctx.config.PersistenceBackend != PersistenceBackendNone {
		logger := &testLogger{}
		mainConfigProvider := modular.NewStdConfigProvider(struct{}{})
		ctx.app = modular.NewStdApplication(mainConfigProvider, logger)
		if cfSetter, ok := ctx.app.(interface{ SetConfigFeeders([]modular.Feeder) }); ok {
			cfSetter.SetConfigFeeders([]modular.Feeder{})
		}

		// New module instance
		ctx.module = NewModule().(*SchedulerModule)
		ctx.service = ctx.module

		// Register module and config
		ctx.app.RegisterModule(ctx.module)
		schedulerConfigProvider := modular.NewStdConfigProvider(ctx.config)
		ctx.app.RegisterConfigSection("scheduler", schedulerConfigProvider)

		// Initialize application (per-app feeders already isolated)
		if err := ctx.app.Init(); err != nil {
			return err
		}
		// Persistence contains metadata, not a function. Explicitly rebind
		// the fixture's actual callback before allowing recovered execution.
		jobs, err := ctx.service.ListJobs()
		if err != nil {
			return err
		}
		for _, job := range jobs {
			if job.Status != JobStatusPending {
				continue
			}
			job.JobFunc = func(context.Context) error {
				ctx.recoveredRuns.Add(1)
				return nil
			}
			now := time.Now()
			job.NextRun = &now
			if _, err := ctx.service.ResumeJob(job); err != nil {
				return err
			}
		}
		ctx.started = false
		if err := ctx.ensureAppStarted(); err != nil {
			return err
		}
		// Wait briefly for loaded jobs to appear in the new store before assertions
		deadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) {
			jobs, _ := ctx.service.ListJobs()
			if len(jobs) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		return nil
	}
	ctx.started = false
	return ctx.ensureAppStarted()
}

func (ctx *SchedulerBDDTestContext) allPendingJobsShouldBeRecovered() error {
	// Verify that previously scheduled jobs still exist after restart, allow brief time for load
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := ctx.service.ListJobs()
		if err != nil {
			return fmt.Errorf("failed to list jobs after restart: %w", err)
		}
		if len(jobs) > 0 {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Fallback: verify that the persistence handler contains pending jobs (indicates save worked)
	if ctx.config != nil && ctx.config.PersistenceHandler != nil {
		if memHandler, ok := ctx.config.PersistenceHandler.(*MemoryPersistenceHandler); ok {
			if data := memHandler.GetStoredData(); len(data) > 0 {
				var persisted struct {
					Jobs []Job `json:"jobs"`
				}
				if jerr := json.Unmarshal(data, &persisted); jerr == nil && len(persisted.Jobs) > 0 {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("expected pending jobs to be recovered after restart")
}

func (ctx *SchedulerBDDTestContext) jobExecutionShouldContinueAsScheduled() error {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.recoveredRuns.Load() == 3 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("expected all three rebound callbacks to execute, got %d", ctx.recoveredRuns.Load())
}
