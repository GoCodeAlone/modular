package database

import (
	"context"
	"database/sql"
	"testing"

	"github.com/GoCodeAlone/modular"
	"github.com/cucumber/godog"
	_ "modernc.org/sqlite" // Import pure-Go SQLite driver for BDD tests (works with CGO_DISABLED)
)

// Database BDD Test Context
type DatabaseBDDTestContext struct {
	app             modular.Application
	module          *Module
	service         DatabaseService
	queryResult     interface{}
	queryError      error
	lastError       error
	transaction     *sql.Tx
	healthStatus    bool
	eventObserver   *TestEventObserver
	connectionError error
}

func (ctx *DatabaseBDDTestContext) resetContext() {
	ctx.app = nil
	ctx.module = nil
	ctx.service = nil
	ctx.queryResult = nil
	ctx.queryError = nil
	ctx.lastError = nil
	ctx.transaction = nil
	ctx.healthStatus = false
	if ctx.eventObserver != nil {
		ctx.eventObserver.Reset()
	}
}

// Simple test logger for database BDD tests
type testLogger struct{}

func (l *testLogger) Debug(msg string, fields ...interface{}) {}
func (l *testLogger) Info(msg string, fields ...interface{})  {}
func (l *testLogger) Warn(msg string, fields ...interface{})  {}
func (l *testLogger) Error(msg string, fields ...interface{}) {}

// Helper function to check if string contains substring
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > len(substr) && (s[:len(substr)] == substr || s[len(s)-len(substr):] == substr || containsSubstring(s, substr)))
}

func containsSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// TestDatabaseModule runs the BDD tests for the database module
func TestDatabaseModule(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeDatabaseScenario,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"features/database_module.feature"},
			TestingT: t,
			Strict:   true,
		},
	}

	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
