# Database Module for Modular

[![Go Reference](https://pkg.go.dev/badge/github.com/GoCodeAlone/modular/modules/database.svg)](https://pkg.go.dev/github.com/GoCodeAlone/modular/modules/database)
[![Modules CI](https://github.com/GoCodeAlone/modular/actions/workflows/modules-ci.yml/badge.svg)](https://github.com/GoCodeAlone/modular/actions/workflows/modules-ci.yml)

A [Modular](https://github.com/GoCodeAlone/modular) module that provides database connectivity and management.

## Overview

The Database module provides a service for connecting to and interacting with SQL databases. It wraps the standard Go `database/sql` package to provide a clean, service-oriented interface that integrates with the Modular framework.

## Features

- Support for multiple database connections with named configurations
- Connection pooling with configurable settings
- Simplified interface for common database operations
- Context-aware database operations for proper cancellation and timeout handling
- Support for transactions

## Installation

```bash
go get github.com/GoCodeAlone/modular/modules/database
```

## Usage

### Importing Database Drivers

The database module uses the standard Go `database/sql` package, which requires you to import the specific database driver you plan to use as a side-effect. Make sure to import your desired driver in your main package:

```go
import (
    "github.com/GoCodeAlone/modular"
    "github.com/GoCodeAlone/modular/modules/database"
    
    // Import database drivers as needed
    _ "github.com/lib/pq"           // PostgreSQL driver
    _ "github.com/go-sql-driver/mysql"    // MySQL driver
    _ "github.com/mattn/go-sqlite3"  // SQLite driver
)
```

You'll also need to add the driver to your module's dependencies:

```bash
# For PostgreSQL
go get github.com/lib/pq

# For MySQL
go get github.com/go-sql-driver/mysql

# For SQLite
go get github.com/mattn/go-sqlite3
```

### Registering the Module

```go
import (
    "github.com/GoCodeAlone/modular"
    "github.com/GoCodeAlone/modular/modules/database"
    _ "github.com/lib/pq" // Import PostgreSQL driver
)

func main() {
    app := modular.NewStdApplication(
        modular.NewStdConfigProvider(configMap),
        logger,
    )
    
    // Register the database module
    app.RegisterModule(database.NewModule())
    
    // Register your modules that depend on the database service
    app.RegisterModule(NewYourModule())
    
    // Run the application
    if err := app.Run(); err != nil {
        logger.Error("Application error", "error", err)
    }
}
```

### Configuration

Configure the database module in your application configuration:

```yaml
database:
  default: "postgres_main"
  connections:
    postgres_main:
      driver: "postgres"
      dsn: "postgres://user:password@localhost:5432/dbname?sslmode=disable"
      max_open_connections: 25
      max_idle_connections: 5
      connection_max_lifetime: 300  # seconds
      connection_max_idle_time: 60  # seconds
    mysql_reporting:
      driver: "mysql"
      dsn: "user:password@tcp(localhost:3306)/reporting"
      max_open_connections: 10
      max_idle_connections: 2
      connection_max_lifetime: 600  # seconds
```

### Default connection selection

`default` selects exactly one configured connection by name. The implicit value is `default`; when connections are configured, a nonempty default must match one of them. A missing default is rejected during initialization rather than silently selecting another database. If an application uses only named connections (for example, `main` and `readonly`), set `default: ""` explicitly, or select the intended named database. An empty connection inventory remains a disabled database module.

### AWS IAM Authentication

The database module supports AWS IAM authentication for RDS databases. When enabled, the module will automatically obtain and refresh IAM authentication tokens from AWS, using them as database passwords.

#### Configuration with AWS IAM Auth

```yaml
database:
  default: "postgres_rds"
  connections:
    postgres_rds:
      driver: "postgres"
      # DSN without password - IAM token will be used as password
      dsn: "postgres://iamuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com:5432/mydb?sslmode=require"
      max_open_connections: 25
      max_idle_connections: 5
      connection_max_lifetime: 300  # seconds
      connection_max_idle_time: 60  # seconds
      aws_iam_auth:
        enabled: true
        region: "us-east-1"                    # AWS region where RDS instance is located
        db_user: "iamuser"                     # Database username for IAM authentication
```

#### AWS IAM Auth Configuration Options

- `enabled`: Boolean flag to enable AWS IAM authentication (required)
- `region`: AWS region where the RDS instance is located (required)
- `db_user`: Database username configured for IAM authentication (required)
- `connection_timeout`: Timeout for database connection tests in seconds (default: 5 seconds)

#### Prerequisites for AWS IAM Authentication

1. **RDS Instance Configuration**: Your RDS instance must have IAM database authentication enabled.

2. **IAM Policy**: The application must have IAM permissions to connect to RDS:
   ```json
   {
       "Version": "2012-10-17",
       "Statement": [
           {
               "Effect": "Allow",
               "Action": [
                   "rds-db:connect"
               ],
               "Resource": [
                   "arn:aws:rds-db:us-east-1:123456789012:dbuser:db-instance-id/iamuser"
               ]
           }
       ]
   }
   ```

3. **Database User**: Create a database user and grant the `rds_iam` role:
   ```sql
   -- For PostgreSQL
   CREATE USER iamuser;
   GRANT rds_iam TO iamuser;
   GRANT CONNECT ON DATABASE mydb TO iamuser;
   GRANT USAGE ON SCHEMA public TO iamuser;
   GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO iamuser;
   
   -- For MySQL
   CREATE USER iamuser IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS';
   GRANT SELECT, INSERT, UPDATE, DELETE ON mydb.* TO iamuser;
   ```

4. **AWS Credentials**: The application must have AWS credentials available through one of:
   - Environment variables (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`)
   - IAM instance profile (for EC2 instances)
   - AWS credentials file
   - IAM roles for service accounts (for EKS)

#### How It Works

The database module uses the [go-db-credential-refresh](https://github.com/davepgreene/go-db-credential-refresh) library to handle AWS IAM token management automatically:

1. **Initialization**: When the database module starts with AWS IAM authentication enabled, it creates a credential store that manages IAM tokens.
2. **Automatic Token Generation**: The credential store generates IAM authentication tokens on-demand using the AWS SDK.
3. **Transparent Token Refresh**: When a connection is established, the connector automatically fetches a fresh token if needed.
4. **Authentication Error Detection**: If a database operation fails due to authentication errors, the connector automatically:
   - Detects the authentication failure
   - Refreshes the IAM token
   - Retries the connection with the new token
5. **No Error Exposure**: Token refresh errors are handled internally, ensuring database clients never see token-related failures.
6. **Backward Compatibility**: For applications that previously passed DSN with password/token placeholders, the module automatically strips any existing passwords from the DSN before processing. This ensures a smooth migration path from the old manual token refresh approach.

This approach eliminates the manual token refresh complexity and ensures connections always use valid credentials without exposing refresh errors to application code.

#### Automatic Credential Refresh

The go-db-credential-refresh library provides several key benefits:

1. **On-Demand Token Refresh**: Tokens are refreshed when needed, not on a fixed schedule.
2. **Authentication Error Recovery**: The connector automatically detects authentication failures and retries with fresh tokens.
3. **Connection-Level Management**: Each new connection gets a fresh token, eliminating stale credential issues.
4. **No Background Goroutines**: Unlike manual refresh approaches, there are no background processes to manage.
5. **Retry Logic**: Built-in retry logic handles transient AWS API failures gracefully.

This design prevents "authentication failed" errors that could occur with manual token management and ensures reliable database connectivity.

**Configuration Example:**
```yaml
database:
  connections:
    postgres_rds:
      driver: "postgres"
      dsn: "postgres://iamuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com:5432/mydb?sslmode=require"
      connection_max_lifetime: 840s   # 14 minutes (let tokens expire naturally at 15 minutes)
      aws_iam_auth:
        enabled: true
        region: "us-east-1"
        db_user: "iamuser"
```

**Best Practices:**
- Set `connection_max_lifetime` to be slightly less than 15 minutes (the IAM token lifetime) to allow connections to naturally expire and be recreated with fresh tokens.
- The library handles authentication errors automatically, so you don't need to worry about manual token refresh intervals.
- The automatic retry logic ensures that transient authentication failures are handled gracefully without impacting your application.

#### Migrating from Previous Versions

If you're upgrading from a previous version that used manual token refresh, the migration is straightforward:

**Configuration Changes:**
- Remove `token_refresh_interval` from your configuration (no longer used)
- Remove `connection_close_grace_period` from your configuration (no longer used)

**DSN Format:**
The module now supports both approaches for backward compatibility:
- **Old approach** (still supported): `postgres://iamuser:token_placeholder@host:5432/db`
- **New approach** (recommended): `postgres://iamuser@host:5432/db`

If your application currently passes a DSN with a password or token placeholder, the module will automatically strip it and handle credentials internally. This means you don't need to change your DSN format immediately, but it's recommended to remove any password/token placeholders as they are no longer needed.

**Code Changes:**
No code changes are required. The module API remains unchanged and the new implementation is fully backward compatible.

#### Dependencies

AWS IAM authentication uses the following libraries:
- `github.com/davepgreene/go-db-credential-refresh` - Automatic credential refresh handling
- `github.com/davepgreene/go-db-credential-refresh/store/awsrds` - AWS RDS IAM token store
- `github.com/aws/aws-sdk-go-v2/config` - AWS SDK configuration
- `github.com/aws/aws-sdk-go-v2/feature/rds/auth` - RDS IAM authentication token generation

These dependencies are automatically included when you use the database module with AWS IAM authentication enabled.

### Using the Database Service

```go
type YourModule struct {
    dbService database.DatabaseService
}

// Request the database service
func (m *YourModule) RequiresServices() []modular.ServiceDependency {
    return []modular.ServiceDependency{
        {
            Name:     "database.service",
            Required: true,
        },
        // If you need a specific database connection:
        {
            Name:     "database.service.mysql_reporting",
            Required: true,
        },
    }
}

// Inject the service using constructor injection
func (m *YourModule) Constructor() modular.ModuleConstructor {
    return func(app *modular.StdApplication, services map[string]any) (modular.Module, error) {
        // Get the default database service
        dbService, ok := services["database.service"].(database.DatabaseService)
        if !ok {
            return nil, fmt.Errorf("service 'database.service' not found or wrong type")
        }
        
        // Get a specific database connection
        reportingDB, ok := services["database.service.mysql_reporting"].(database.DatabaseService)
        if !ok {
            return nil, fmt.Errorf("service 'database.service.mysql_reporting' not found or wrong type")
        }
        
        return &YourModule{
            dbService: dbService,
        }, nil
    }
}

// Example of using the database service
func (m *YourModule) GetUserData(ctx context.Context, userID int64) (*User, error) {
    user := &User{}
    
    row := m.dbService.QueryRowContext(ctx, 
        "SELECT id, name, email FROM users WHERE id = $1", userID)
    
    err := row.Scan(&user.ID, &user.Name, &user.Email)
    if err != nil {
        if err == sql.ErrNoRows {
            return nil, fmt.Errorf("user not found: %d", userID)
        }
        return nil, err
    }
    
    return user, nil
}

// Example of a transaction
func (m *YourModule) TransferFunds(ctx context.Context, fromAccount, toAccount int64, amount float64) error {
    tx, err := m.dbService.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    
    defer func() {
        if err != nil {
            tx.Rollback()
            return
        }
    }()
    
    // Debit from source account
    _, err = tx.ExecContext(ctx, 
        "UPDATE accounts SET balance = balance - $1 WHERE id = $2", amount, fromAccount)
    if err != nil {
        return err
    }
    
    // Credit to destination account
    _, err = tx.ExecContext(ctx,
        "UPDATE accounts SET balance = balance + $1 WHERE id = $2", amount, toAccount)
    if err != nil {
        return err
    }
    
    // Commit the transaction
    return tx.Commit()
}
```

### Working with multiple database connections

```go
type MultiDBModule struct {
    dbManager *database.Module
}

// Request the database manager
func (m *MultiDBModule) RequiresServices() []modular.ServiceDependency {
    return []modular.ServiceDependency{
        {
            Name:     "database.manager",
            Required: true,
        },
    }
}

// Inject the manager using constructor injection
func (m *MultiDBModule) Constructor() modular.ModuleConstructor {
    return func(app *modular.StdApplication, services map[string]any) (modular.Module, error) {
        dbManager, ok := services["database.manager"].(*database.Module)
        if !ok {
            return nil, fmt.Errorf("service 'database.manager' not found or wrong type")
        }
        
        return &MultiDBModule{
            dbManager: dbManager,
        }, nil
    }
}

// Example of using multiple database connections
func (m *MultiDBModule) ProcessData(ctx context.Context) error {
    // Get specific connections
    sourceDB, exists := m.dbManager.GetConnection("postgres_main")
    if !exists {
        return fmt.Errorf("source database connection not found")
    }
    
    reportingDB, exists := m.dbManager.GetConnection("mysql_reporting")
    if !exists {
        return fmt.Errorf("reporting database connection not found")
    }
    
    // Read from source
    rows, err := sourceDB.QueryContext(ctx, "SELECT id, data FROM source_table")
    if err != nil {
        return err
    }
    defer rows.Close()
    
    // Process and write to reporting
    for rows.Next() {
        var id int64
        var data string
        
        if err := rows.Scan(&id, &data); err != nil {
            return err
        }
        
        // Process and write to reporting DB
        _, err = reportingDB.ExecuteContext(ctx,
            "INSERT INTO processed_data (source_id, data) VALUES (?, ?)", 
            id, processData(data))
        if err != nil {
            return err
        }
    }
    
    return rows.Err()
}
```

## API Reference

### Types

#### DatabaseService

```go
type DatabaseService interface {
    // Connect establishes the database connection
    Connect() error
    
    // Close closes the database connection
    Close() error
    
    // DB returns the underlying database connection
    DB() *sql.DB
    
    // Ping verifies the database connection is still alive
    Ping(ctx context.Context) error
    
    // Stats returns database statistics
    Stats() sql.DBStats
    
    // ExecuteContext executes a query without returning any rows
    ExecuteContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
    
    // Execute executes a query without returning any rows (using default context)
    Execute(query string, args ...interface{}) (sql.Result, error)
    
    // QueryContext executes a query that returns rows
    QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
    
    // Query executes a query that returns rows (using default context)
    Query(query string, args ...interface{}) (*sql.Rows, error)
    
    // QueryRowContext executes a query that returns a single row
    QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
    
    // QueryRow executes a query that returns a single row (using default context)
    QueryRow(query string, args ...interface{}) *sql.Row
    
    // BeginTx starts a transaction
    BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
    
    // Begin starts a transaction with default options
    Begin() (*sql.Tx, error)
}
```

#### Module Manager Methods

```go
// GetConnection returns a database service by name
func (m *Module) GetConnection(name string) (DatabaseService, bool)

// GetDefaultConnection returns the default database service
func (m *Module) GetDefaultConnection() DatabaseService

// GetConnections returns all configured database connections
func (m *Module) GetConnections() map[string]DatabaseService
```

## License

[MIT License](../../LICENSE)

## Optional query profiling

Use the shared `github.com/GoCodeAlone/modular/dbobserve` package with a
caller-owned `dbobserve.NewQueryObserver(operationSlots, eventLimit)` and
`dbobserve.WithQueryObserver(ctx, observer, slot)` to profile existing database service
calls. Slots are numeric, defined by trusted application code (maximum 64),
not request identifiers or SQL. The event limit is 0–128; zero keeps aggregate
statistics without retaining events. Snapshot returns copies of fixed-size
per-slot/stage/outcome counters, latency buckets, total/max nanoseconds, and
bounded individual events. Counters saturate. Started/completed count
observations, not necessarily distinct queries. Events may be discarded and
unfinished observations are not successful queries.

`ExecContext` (including `ExecuteContext`) records the complete API invocation;
`QueryContext` records only acquisition and opening rows, not iteration,
Scan or Close. These timings include database/sql pool wait and internal
driver behavior; they are not server-side SQL timings. Direct `DB()`,
transaction/statement operations and `QueryRowContext` are not automatically
observed. At their existing call sites, opt in with
`finish := dbobserve.BeginQueryObservation(ctx, dbobserve.QueryComplete)` and, when nonnil,
`finish(err)` after the actual Scan or row consumption/Close, including the
actual failure. Do not double-wrap the same boundary. No new database
connection or transaction is created by the observer.

The recorder does not receive SQL, arguments, rows, DSNs, error strings,
tenant IDs or credentials; it does no sink I/O. Callers choose whether and how
to export snapshots, with restricted aggregate labels. Existing pool metrics
and legacy query events are unchanged; this recorder is not a policy to make
legacy raw SQL logging safe.
