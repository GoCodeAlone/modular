package modular

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"
)

var (
	// ErrFailedStartOwnerMismatch reports a change in enrolled owners or dependencies.
	ErrFailedStartOwnerMismatch = errors.New("failed-start ownership changed")
	errInvalidRecovery          = errors.New("invalid failed-start recovery enrollment")
	errRecoveryState            = errors.New("failed-start recovery requires a fresh initialized application")
)

// WithFailedStartRecovery opts a plain, serial StdApplication into cleanup
// after Start fails following successful Init. Enroll every owned module by
// pointer, listing its direct cleanup providers (also required dependency
// edges). Use an empty list for an owner with no cleanup borrows. Service
// injection, constructors, decorators, plugins and reload are not supported.
//
// Enrollment promises cooperative callbacks: Stop works after Init alone
// and partial Start, returns nil only after confirmed release, and safely
// reconciles an uncertain prior attempt. Cancellation and PreStop must keep
// cleanup handles usable. Only successful starters drain. Each phase shares
// a positive budget. Callbacks must honor deadlines. Serialize lifecycle calls,
// keep owners and dependencies stable, and do not reenter from callbacks.
//
// On failure, Start returns the cause joined with cleanup errors. Stop retries
// outstanding releases only. A failed generation cannot restart. Failed Init
// has no rollback. Healthy shutdown retains the ordinary Stop semantics.
func WithFailedStartRecovery(owners map[Module][]Module, drain, stop time.Duration) Option {
	enrolled := make(map[Module][]Module, len(owners))
	for m, deps := range owners {
		enrolled[m] = slices.Clone(deps)
	}
	return func(b *ApplicationBuilder) error {
		if b.recovery != nil || drain <= 0 || stop <= 0 || len(enrolled) == 0 {
			return errInvalidRecovery
		}
		b.recovery = &failedStartRecovery{enrolled: enrolled, drain: drain, stop: stop}
		return nil
	}
}

type failedStartRecovery struct {
	enrolled          map[Module][]Module
	drain, stop       time.Duration
	owners            ModuleRegistry
	order             []string
	graph             map[string][]string
	started, released map[string]bool
	failed, cleaning  bool
}

func validRecoveryOwner(m Module) bool {
	v := reflect.ValueOf(m)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Type().Size() == 0 {
		return false
	}
	_, canStop := m.(Stoppable)
	_, constructor := m.(Constructable)
	return canStop && !constructor
}

func (r *failedStartRecovery) bind(b *ApplicationBuilder) error {
	if b.baseApp != nil || b.enableObserver || b.enableTenant || b.tenantGuardConfig != nil ||
		b.parallelInit || b.dynamicReload || len(b.plugins)+len(b.configDecorators)+len(b.configLoadedHooks) > 0 ||
		len(b.modules) != len(r.enrolled) {
		return errInvalidRecovery
	}
	r.owners = make(ModuleRegistry, len(b.modules))
	names := make(map[Module]string, len(b.modules))
	for _, m := range b.modules {
		if !validRecoveryOwner(m) {
			return errInvalidRecovery
		}
		name := m.Name()
		if _, ok := r.enrolled[m]; !ok || name == "" || r.owners[name] != nil || names[m] != "" {
			return errInvalidRecovery
		}
		names[m] = name
		r.owners[name] = m
	}
	for _, deps := range r.enrolled {
		for _, dep := range deps {
			if !validRecoveryOwner(dep) || names[dep] == "" {
				return errInvalidRecovery
			}
		}
	}
	return nil
}

// Compare identities first. Never call even metadata methods on replacements.
func (r *failedStartRecovery) checkOwners(current ModuleRegistry) error {
	if len(current) != len(r.owners) {
		return ErrFailedStartOwnerMismatch
	}
	for name, owner := range r.owners {
		if current[name] != owner {
			return ErrFailedStartOwnerMismatch
		}
	}
	for name, m := range r.owners {
		if m.Name() != name {
			return ErrFailedStartOwnerMismatch
		}
		if services, ok := m.(ServiceAware); ok && (len(services.RequiresServices()) != 0 || len(services.ProvidesServices()) != 0) {
			return fmt.Errorf("%w: service binding on %s", errInvalidRecovery, name)
		}
	}
	return nil
}

func (r *failedStartRecovery) freeze(order []string, graph map[string][]string) error {
	r.order = slices.Clone(order)
	r.graph = make(map[string][]string, len(graph))
	for name, deps := range graph {
		for _, borrow := range r.enrolled[r.owners[name]] {
			if !slices.Contains(deps, borrow.Name()) {
				return fmt.Errorf("%w: missing cleanup dependency of %s", errInvalidRecovery, name)
			}
		}
		r.graph[name] = slices.Clone(deps)
	}
	r.started = make(map[string]bool)
	r.released = make(map[string]bool)
	return nil
}

func (r *failedStartRecovery) unchanged(order []string, graph map[string][]string) bool {
	return slices.Equal(order, r.order) && maps.EqualFunc(graph, r.graph, slices.Equal[[]string])
}

func (r *failedStartRecovery) unwind(app *StdApplication, cause error) error {
	r.failed = true
	r.cleaning = true
	defer func() { r.cleaning = false }()
	app.cancel()
	app.setPhase(PhaseDraining)
	ctx, cancel := context.WithTimeout(context.Background(), r.drain)
	var errs []error
	for _, name := range slices.Backward(r.order) {
		d, ok := r.owners[name].(Drainable)
		if !ok || !r.started[name] {
			continue
		}
		if cleanupDeadlineError(ctx) != nil {
			break
		}
		if err := d.PreStop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("drain %s: %w", name, err))
		}
	}
	if err := cleanupDeadlineError(ctx); err != nil {
		errs = append(errs, fmt.Errorf("drain: %w", err))
	}
	cancel()
	app.setPhase(PhaseStopping)
	return errors.Join(cause, errors.Join(errs...), r.release(app))
}

func (r *failedStartRecovery) release(app *StdApplication) error {
	if len(r.released) == len(r.order) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.stop)
	defer cancel()
	held := make(map[string]bool)
	var errs []error
	for _, name := range slices.Backward(r.order) {
		if r.released[name] {
			continue
		}
		if cleanupDeadlineError(ctx) != nil {
			break
		}
		if !held[name] {
			err := r.owners[name].(Stoppable).Stop(ctx)
			if err == nil && cleanupDeadlineError(ctx) == nil {
				r.released[name] = true
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("stop %s: %w", name, err))
			}
		}
		// Reverse topological order propagates a hold to every ancestor
		// before any of those providers can be asked to release.
		for _, dep := range r.graph[name] {
			held[dep] = true
		}
	}
	if err := cleanupDeadlineError(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stop: %w", err))
	}
	if len(r.released) == len(r.order) {
		app.setPhase(PhaseStopped)
	}
	return errors.Join(errs...)
}

// A deadline may pass before its timer goroutine is scheduled. A late nil
// result still needs reconciliation by the cooperative owner.
func cleanupDeadlineError(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	if ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("cleanup context: %w", err)
	}
	return nil
}
