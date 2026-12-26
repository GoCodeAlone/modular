package database

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Database migration events and handling

func (ctx *DatabaseBDDTestContext) aDatabaseMigrationIsInitiated() error {
	// Reset event observer to capture only this scenario's events
	ctx.eventObserver.Reset()

	// Create a simple test migration
	migration := Migration{
		ID:      "test-migration-001",
		Version: "1.0.0",
		SQL:     "CREATE TABLE IF NOT EXISTS test_table (id INTEGER PRIMARY KEY, name TEXT)",
		Up:      true,
	}

	// Get the database service and set up event emission
	if ctx.service == nil {
		return fmt.Errorf("database service unavailable")
	}
	// Set the database module as the event emitter for the service
	ctx.service.SetEventEmitter(ctx.module)

	// Create migrations table first
	err := ctx.service.CreateMigrationsTable(context.Background())
	if err != nil {
		return fmt.Errorf("failed to create migrations table: %w", err)
	}

	// Run the migration - this should emit the migration started event
	err = ctx.service.RunMigration(context.Background(), migration)
	if err != nil {
		ctx.lastError = err
		return fmt.Errorf("migration failed: %w", err)
	}

	return nil
}

// The module emits asynchronously; only a matching migration receipt can
// satisfy the assertion. Use the same bounded event-driven wait for all
// migration outcomes, rather than assuming immediate observer delivery.
func (ctx *DatabaseBDDTestContext) awaitMigrationReceipt(eventType, id, version string) (migrationEventReceipt, error) {
	if ctx.eventObserver == nil {
		return migrationEventReceipt{}, fmt.Errorf("migration event observer unavailable")
	}
	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	receipt, err := ctx.eventObserver.waitForMigrationReceipt(deadline, eventType, id)
	if err != nil {
		return migrationEventReceipt{}, err
	}
	if receipt.Version != version {
		return migrationEventReceipt{}, fmt.Errorf("migration %q event has wrong version %q", id, receipt.Version)
	}
	return receipt, nil
}

func (ctx *DatabaseBDDTestContext) aMigrationStartedEventShouldBeEmitted() error {
	_, err := ctx.awaitMigrationReceipt(EventTypeMigrationStarted, "test-migration-001", "1.0.0")
	return err
}

func (ctx *DatabaseBDDTestContext) theEventShouldContainMigrationMetadata() error {
	_, err := ctx.awaitMigrationReceipt(EventTypeMigrationStarted, "test-migration-001", "1.0.0")
	return err
}

func (ctx *DatabaseBDDTestContext) aDatabaseMigrationCompletesSuccessfully() error {
	// Reset event observer to capture only this scenario's events
	ctx.eventObserver.Reset()

	// Create a test migration that will complete successfully
	migration := Migration{
		ID:      "test-migration-002",
		Version: "1.1.0",
		SQL:     "CREATE TABLE IF NOT EXISTS completed_table (id INTEGER PRIMARY KEY, status TEXT DEFAULT 'completed')",
		Up:      true,
	}

	// Get the database service and set up event emission
	if ctx.service == nil {
		return fmt.Errorf("database service unavailable")
	}
	// Set the database module as the event emitter for the service
	ctx.service.SetEventEmitter(ctx.module)

	// Create migrations table first
	err := ctx.service.CreateMigrationsTable(context.Background())
	if err != nil {
		return fmt.Errorf("failed to create migrations table: %w", err)
	}

	// Run the migration - this should emit migration started and completed events
	err = ctx.service.RunMigration(context.Background(), migration)
	if err != nil {
		ctx.lastError = err
		return fmt.Errorf("migration failed: %w", err)
	}

	return nil
}

func (ctx *DatabaseBDDTestContext) aMigrationCompletedEventShouldBeEmitted() error {
	_, err := ctx.awaitMigrationReceipt(EventTypeMigrationCompleted, "test-migration-002", "1.1.0")
	return err
}

func (ctx *DatabaseBDDTestContext) theEventShouldContainMigrationResults() error {
	_, err := ctx.awaitMigrationReceipt(EventTypeMigrationCompleted, "test-migration-002", "1.1.0")
	return err
}

func (ctx *DatabaseBDDTestContext) aDatabaseMigrationFailsWithErrors() error {
	// Reset event observer to capture only this scenario's events
	ctx.eventObserver.Reset()

	// Create a migration with invalid SQL that will fail
	migration := Migration{
		ID:      "test-migration-fail",
		Version: "1.2.0",
		SQL:     "CREATE TABLE duplicate_table (id INTEGER PRIMARY KEY); CREATE TABLE duplicate_table (name TEXT);", // This will fail due to duplicate table
		Up:      true,
	}

	if ctx.service == nil {
		return fmt.Errorf("database service unavailable")
	}
	ctx.service.SetEventEmitter(ctx.module)
	if err := ctx.service.CreateMigrationsTable(context.Background()); err != nil {
		return fmt.Errorf("failed to prepare migrations table: %w", err)
	}
	// The operation itself must fail. A matching event is not a substitute for
	// the actual error; a successful migration would be a broken fixture.
	err := ctx.service.RunMigration(context.Background(), migration)
	if err == nil {
		return fmt.Errorf("expected migration %q to fail", migration.ID)
	}
	ctx.lastError = err
	return nil
}

func (ctx *DatabaseBDDTestContext) aMigrationFailedEventShouldBeEmitted() error {
	_, err := ctx.awaitMigrationReceipt(EventTypeMigrationFailed, "test-migration-fail", "1.2.0")
	return err
}

func (ctx *DatabaseBDDTestContext) theEventShouldContainFailureDetails() error {
	receipt, err := ctx.awaitMigrationReceipt(EventTypeMigrationFailed, "test-migration-fail", "1.2.0")
	if err != nil {
		return err
	}
	return validateMigrationFailureReceipt(receipt, ctx.lastError)
}

func validateMigrationFailureReceipt(receipt migrationEventReceipt, migrationErr error) error {
	// The observer receives the raw SQL error. The registered lazy service,
	// concrete service and migration implementation add their own wrappers.
	// Require the exact terminal cause of a bounded, unambiguous linear chain.
	const maxWrappers = 8
	for depth, cause := 0, migrationErr; cause != nil && depth <= maxWrappers; depth++ {
		if _, joined := cause.(interface{ Unwrap() []error }); joined {
			break
		}
		next := errors.Unwrap(cause)
		if next == nil {
			if depth > 0 && receipt.Error != "" && receipt.Error == cause.Error() {
				return nil
			}
			break
		}
		cause = next
	}
	return fmt.Errorf("migration failure event does not describe the exact actual migration error cause")
}
