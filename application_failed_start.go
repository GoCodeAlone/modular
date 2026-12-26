package modular

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

var (
	// ErrApplicationLifecycleBusy denotes an existing lifecycle operation.
	ErrApplicationLifecycleBusy = errors.New("application lifecycle operation in progress")
	// ErrApplicationFailedStart requires a fresh instance after failed-start cleanup.
	ErrApplicationFailedStart = errors.New("application start generation failed; fresh instance required")
	// ErrFailedStartCleanupPending means release has not been confirmed.
	ErrFailedStartCleanupPending = errors.New("failed-start cleanup remains unconfirmed")
	errStartupGraphDrift         = errors.New("initialized module ownership or dependency graph changed before start")
)

// FailedStartStopRetrySafe declares that Stop may be repeated after a known
// completed failed-start cleanup error, even if prerequisites were released.
// It does not authorize retry after timeout, panic or unknown completion.
// The marker is checked by type assertion; the method is never invoked.
type FailedStartStopRetrySafe interface{ FailedStartStopRetrySafe() }

// FailedStartDrainRetrySafe makes the same declaration for PreStop only.
type FailedStartDrainRetrySafe interface{ FailedStartDrainRetrySafe() }

type lifecycleModuleOwner struct {
	name   string
	module Module
	token  uint64
}

type startupCleanupKind uint8

const (
	startupDrain startupCleanupKind = iota
	startupStop
	startupUnowned
)

func (k startupCleanupKind) String() string {
	switch k {
	case startupDrain:
		return "drain"
	case startupStop:
		return "stop"
	case startupUnowned:
		return "unowned"
	default:
		return "unowned"
	}
}

type startupCleanupResult struct {
	err     error
	unknown bool
}
type startupCleanupOperation struct {
	owner              lifecycleModuleOwner
	kind               startupCleanupKind
	completed, unknown bool
	err                error
	flight             <-chan startupCleanupResult
}
type failedStartRecovery struct {
	ops   []startupCleanupOperation
	clean bool
}

// Admission is short-held and never spans a user callback or phase hook.
func (app *StdApplication) beginLifecycle(allowFailed bool) error {
	app.lifecycleMu.Lock()
	defer app.lifecycleMu.Unlock()
	if app.lifecycleBusy {
		return ErrApplicationLifecycleBusy
	}
	if app.failedStart != nil && !allowFailed {
		return ErrApplicationFailedStart
	}
	app.lifecycleBusy = true
	return nil
}
func (app *StdApplication) endLifecycle() {
	app.lifecycleMu.Lock()
	app.lifecycleBusy = false
	app.registrationOpen = false
	app.lifecycleMu.Unlock()
}

func (app *StdApplication) setRegistrationOpen(open bool) {
	app.lifecycleMu.Lock()
	app.registrationOpen = open
	app.lifecycleMu.Unlock()
}

// Module registration is serialized against lifecycle admission. Only the
// safe config-loaded pre-graph callback stage permits registration during Init.
func (app *StdApplication) registerModule(module Module) bool {
	name := module.Name()
	app.lifecycleMu.Lock()
	defer app.lifecycleMu.Unlock()
	if app.failedStart != nil || (app.lifecycleBusy && !app.registrationOpen) {
		return false
	}
	if app.moduleTokens == nil {
		app.moduleTokens = make(map[string]uint64)
	}
	app.nextModuleToken++
	app.moduleTokens[name] = app.nextModuleToken
	app.moduleRegistry[name] = module
	return true
}
func detachedLifecycleGraph(graph map[string][]string) map[string][]string {
	out := make(map[string][]string, len(graph))
	for name, edges := range graph {
		copyOf := slices.Clone(edges)
		slices.Sort(copyOf)
		out[name] = slices.Compact(copyOf)
	}
	return out
}
func (app *StdApplication) captureInitializedOwner(name string, module Module) {
	app.lifecycleMu.Lock()
	defer app.lifecycleMu.Unlock()
	if app.moduleTokens == nil {
		app.moduleTokens = make(map[string]uint64)
	}
	token := app.moduleTokens[name]
	if token == 0 {
		app.nextModuleToken++
		token = app.nextModuleToken
		app.moduleTokens[name] = token
	}
	if app.initializedCapture == nil {
		app.initializedCapture = make(map[string]lifecycleModuleOwner)
	}
	app.initializedCapture[name] = lifecycleModuleOwner{name: name, module: module, token: token}
}
func (app *StdApplication) freezeInitializedOwners(order []string, graph map[string][]string) {
	app.initializedOwners = make([]lifecycleModuleOwner, 0, len(order))
	for _, name := range order {
		app.initializedOwners = append(app.initializedOwners, app.initializedCapture[name])
	}
	app.initializedGraph = graph
}
func (app *StdApplication) initializedGraphMatches(graph map[string][]string) bool {
	if !maps.EqualFunc(app.initializedGraph, detachedLifecycleGraph(graph), func(a, b []string) bool { return slices.Equal(a, b) }) {
		return false
	}
	for _, owner := range app.initializedOwners {
		if owner.module == nil || app.moduleTokens[owner.name] != owner.token {
			return false
		}
	}
	return true
}

// Capture exact initialized objects (or the legacy attempted prefix when Start
// was called without Init). Never resolve the current registry for rollback.
func (app *StdApplication) recoverFailedStart(primary error, attempted, started []lifecycleModuleOwner) error {
	recovery := &failedStartRecovery{}
	drainOwners := make(map[string]bool, len(started))
	for i := len(started) - 1; i >= 0; i-- {
		owner := started[i]
		if _, ok := owner.module.(Drainable); ok {
			drainOwners[owner.name] = true
			recovery.ops = append(recovery.ops, startupCleanupOperation{owner: owner, kind: startupDrain})
		}
	}
	owners := app.initializedOwners
	if !app.initialized {
		owners = attempted
	}
	attemptedNames := make(map[string]bool, len(attempted))
	for _, owner := range attempted {
		attemptedNames[owner.name] = true
	}
	for i := len(owners) - 1; i >= 0; i-- {
		owner := owners[i]
		if _, ok := owner.module.(Stoppable); ok {
			recovery.ops = append(recovery.ops, startupCleanupOperation{owner: owner, kind: startupStop})
		} else if attemptedNames[owner.name] && !drainOwners[owner.name] {
			recovery.ops = append(recovery.ops, startupCleanupOperation{owner: owner, kind: startupUnowned, completed: true, unknown: true, err: ErrFailedStartCleanupPending})
		}
	}
	app.lifecycleMu.Lock()
	app.failedStart = recovery
	app.lifecycleMu.Unlock()
	if app.cancel != nil {
		app.cancel()
	}
	app.setPhase(PhaseDraining)
	cleanupErr := app.resumeFailedStartCleanup()
	return errors.Join(primary, cleanupErr)
}

func (op *startupCleanupOperation) retrySafe() bool {
	if op.unknown {
		return false
	}
	switch op.kind {
	case startupDrain:
		// A Stoppable owner is reconciled by its Stop, not a second drain.
		if _, stoppable := op.owner.module.(Stoppable); stoppable {
			return false
		}
		_, ok := op.owner.module.(FailedStartDrainRetrySafe)
		return ok
	case startupStop:
		_, ok := op.owner.module.(FailedStartStopRetrySafe)
		return ok
	case startupUnowned:
		return false
	default:
		return false
	}
}
func (op *startupCleanupOperation) invoke(ctx context.Context) {
	result := make(chan startupCleanupResult, 1)
	op.flight = result
	go func() {
		r := startupCleanupResult{}
		returned := false
		defer func() {
			if recover() != nil || !returned {
				r.err = ErrFailedStartCleanupPending
				r.unknown = true
			}
			if errors.Is(r.err, context.Canceled) || errors.Is(r.err, context.DeadlineExceeded) {
				r.unknown = true
			}
			if ctx.Err() != nil {
				r.err = errors.Join(r.err, ctx.Err())
				r.unknown = true
			}
			result <- r
		}()
		switch op.kind {
		case startupDrain:
			r.err = op.owner.module.(Drainable).PreStop(ctx)
		case startupStop:
			r.err = op.owner.module.(Stoppable).Stop(ctx)
		case startupUnowned:
			r.err = ErrFailedStartCleanupPending
			r.unknown = true
		default:
			r.err = ErrFailedStartCleanupPending
			r.unknown = true
		}
		returned = true
	}()
}
func (op *startupCleanupOperation) observe(ctx context.Context) bool {
	var r startupCleanupResult
	select {
	case r = <-op.flight:
	default:
		select {
		case r = <-op.flight:
		case <-ctx.Done():
			return false
		}
	}
	op.flight = nil
	op.completed = true
	op.err = r.err
	op.unknown = r.unknown
	return true
}
func (op *startupCleanupOperation) unresolved() bool {
	return !op.completed || op.err != nil || op.unknown || op.flight != nil
}
func (op *startupCleanupOperation) labeled(err error) error {
	return fmt.Errorf("failed-start %s %s: %w", op.kind, op.owner.name, err)
}

// One bounded cleanup pass. A physical callback that outlives its context is
// retained and may only be observed on a later Stop; no later owner is touched
// while it is active. A deadline or panic never becomes a retryable error.
func (app *StdApplication) resumeFailedStartCleanup() error {
	recovery := app.failedStart
	if recovery.clean {
		return nil
	}
	drainBudget := app.drainTimeout
	if drainBudget <= 0 {
		drainBudget = defaultDrainTimeout
	}
	drainCtx, drainCancel := context.WithTimeout(context.Background(), drainBudget)
	defer drainCancel()
	var stopCtx context.Context
	var errs []error
	contextFor := func(kind startupCleanupKind) context.Context {
		if kind == startupDrain {
			return drainCtx
		}
		if app.Phase() != PhaseStopping {
			app.setPhase(PhaseStopping)
		}
		return stopCtx
	}
	// An earlier timeout may leave a later callback physically active. Observe
	// that exact flight before issuing even a retry of an earlier operation.
	observed := -1
	for i := range recovery.ops {
		op := &recovery.ops[i]
		if op.flight == nil {
			continue
		}
		if op.kind != startupDrain && stopCtx == nil {
			var cancel context.CancelFunc
			stopCtx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
		}
		ctx := contextFor(op.kind)
		if !op.observe(ctx) {
			return op.labeled(errors.Join(ErrFailedStartCleanupPending, ctx.Err()))
		}
		if op.unknown {
			return op.labeled(errors.Join(ErrFailedStartCleanupPending, op.err))
		}
		observed = i
		break
	}
	for i := range recovery.ops {
		op := &recovery.ops[i]
		if !op.unresolved() && i != observed {
			continue
		}
		if op.kind != startupDrain && stopCtx == nil {
			var cancel context.CancelFunc
			stopCtx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
		}
		ctx := contextFor(op.kind)
		if op.unknown {
			// No automatic proof of release after a deadline/panic or missing
			// declared cleanup. Do not start cleanup of subsequent owners.
			errs = append(errs, op.labeled(errors.Join(ErrFailedStartCleanupPending, op.err)))
			return errors.Join(errs...)
		}
		if i != observed && (!op.completed || op.retrySafe()) {
			if ctx.Err() != nil {
				errs = append(errs, op.labeled(errors.Join(ErrFailedStartCleanupPending, ctx.Err())))
				return errors.Join(errs...)
			}
			op.invoke(ctx)
			if !op.observe(ctx) {
				errs = append(errs, op.labeled(errors.Join(ErrFailedStartCleanupPending, ctx.Err())))
				return errors.Join(errs...)
			}
			if op.unknown {
				errs = append(errs, op.labeled(errors.Join(ErrFailedStartCleanupPending, op.err)))
				return errors.Join(errs...)
			}
		}
		if op.err != nil {
			errs = append(errs, op.labeled(op.err))
		}
		if op.kind == startupStop && !op.unresolved() {
			// Successful Stop confirms custody for its own known completed drain error.
			for j := range i {
				drain := &recovery.ops[j]
				if drain.kind == startupDrain && drain.owner.name == op.owner.name && drain.flight == nil && !drain.unknown {
					drain.err = nil
				}
			}
		}
	}

	for i := range recovery.ops {
		if recovery.ops[i].unresolved() {
			if app.Phase() != PhaseStopping {
				app.setPhase(PhaseStopping)
			}
			return errors.Join(append(errs, ErrFailedStartCleanupPending)...)
		}
	}
	if app.Phase() != PhaseStopping {
		app.setPhase(PhaseStopping)
	}
	recovery.clean = true
	app.setPhase(PhaseStopped)
	return errors.Join(errs...)
}
