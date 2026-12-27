package eventbus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrBorrowedEngine       = errors.New("owned router does not accept borrowed engines")
	ErrInvalidEngineBinding = errors.New("invalid owned engine binding")
	ErrEngineLifecycleBusy  = errors.New("engine lifecycle transition in progress")
	ErrEngineLifecycleOwner = errors.New("only the owning module can transition this router")
	ErrEnginePlanUsed       = errors.New("owned engine plan already used")
	ErrEngineReleasePending = errors.New("engine release requires owner reconciliation")
)

// EngineBinding explicitly transfers a fresh, inert custom engine to a single
// owner. A successful Start pairs with Stop. A failed Start pairs only with
// CleanupFailedStart, even if no resources were acquired. Both callbacks must
// honor their deadlines and return nil only after workers exit and resources
// are released. Never share the instance or its underlying resources.
type EngineBinding struct {
	Name               string
	Bus                EventBus
	Owned              bool
	CleanupFailedStart func(context.Context) error
}

type engineAttempt struct {
	binding EngineBinding
	cancel  context.CancelFunc
	release func(context.Context) error
}

// One immutable plan per router. The transition flag excludes concurrent and
// nested lifecycle requests. No mutex is held while calling an engine.
type ownedLifecycle struct {
	module     *EventBusModule
	plan       []EngineBinding
	transition atomic.Bool
	used       bool

	mu       sync.Mutex
	current  []engineAttempt
	pending  []engineAttempt
	inflight int
	drained  chan struct{}
}

func newOwnedLifecycle(bindings []EngineBinding) (*ownedLifecycle, error) {
	if len(bindings) == 0 {
		return nil, ErrInvalidEngineBinding
	}
	names := make(map[string]bool)
	instances := make(map[EventBus]bool)
	for _, b := range bindings {
		if !b.Owned {
			return nil, ErrBorrowedEngine
		}
		v := reflect.ValueOf(b.Bus)
		if b.Name == "" || names[b.Name] || b.CleanupFailedStart == nil ||
			v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Type().Size() == 0 || instances[b.Bus] {
			return nil, fmt.Errorf("%w: %s", ErrInvalidEngineBinding, b.Name)
		}
		switch b.Bus.(type) {
		case *MemoryEventBus, *DurableMemoryEventBus, *CustomMemoryEventBus, *KafkaEventBus, *NatsEventBus, *KinesisEventBus, *RedisEventBus:
			return nil, fmt.Errorf("%w: built-in %s", ErrInvalidEngineBinding, b.Name)
		}
		names[b.Name], instances[b.Bus] = true, true
	}
	return &ownedLifecycle{plan: slices.Clone(bindings)}, nil
}

// NewOwnedModule creates a single-use module with explicit startup recovery.
// Init must supply one custom engine configuration per binding, in start order.
func NewOwnedModule(bindings []EngineBinding) (*EventBusModule, error) {
	o, err := newOwnedLifecycle(bindings)
	if err != nil {
		return nil, err
	}
	m := &EventBusModule{name: ModuleName, owned: o}
	o.module = m
	return m, nil
}

// NewOwnedEngineRouter creates a standalone, single-use recovering router.
// It never invokes registered factories or takes over borrowed instances.
func NewOwnedEngineRouter(config *EventBusConfig, bindings []EngineBinding) (*EngineRouter, error) {
	o, err := newOwnedLifecycle(bindings)
	if err != nil {
		return nil, err
	}
	return o.router(config)
}

func (o *ownedLifecycle) router(config *EventBusConfig) (*EngineRouter, error) {
	if config == nil || len(config.Engines) != len(o.plan) {
		return nil, ErrInvalidEngineBinding
	}
	cfg := *config
	if err := cfg.ValidateConfig(); err != nil {
		return nil, err
	}
	bindings := make(map[string]EngineBinding)
	for _, b := range o.plan {
		bindings[b.Name] = b
	}
	r := &EngineRouter{owned: o, engines: make(map[string]EventBus), routing: slices.Clone(cfg.Routing), defaultEngine: cfg.GetDefaultEngine()}
	for i, rule := range r.routing {
		r.routing[i].Topics = slices.Clone(rule.Topics)
	}
	plan := make([]EngineBinding, len(cfg.Engines))
	for i, e := range cfg.Engines {
		b, ok := bindings[e.Name]
		if !ok || e.Type != "custom" || len(e.Config) != 0 {
			return nil, fmt.Errorf("%w: %s", ErrInvalidEngineBinding, e.Name)
		}
		plan[i], r.engines[e.Name] = b, b.Bus
	}
	o.plan = plan
	return r, nil
}

type ownedSubscription struct {
	sub       Subscription
	owner     *ownedLifecycle
	engine    EventBus
	id, topic string
	async     bool
}

// Read metadata while still admitted. Cached handles must not call back into
// a released engine, even for metadata.
func (o *ownedLifecycle) wrap(engine EventBus, sub Subscription) (Subscription, error) {
	if sub == nil || (reflect.ValueOf(sub).Kind() == reflect.Pointer && reflect.ValueOf(sub).IsNil()) {
		return nil, ErrInvalidSubscriptionType
	}
	return &ownedSubscription{sub: sub, owner: o, engine: engine, id: sub.ID(), topic: sub.Topic(), async: sub.IsAsync()}, nil
}

func (s *ownedSubscription) Topic() string { return s.topic }
func (s *ownedSubscription) ID() string    { return s.id }
func (s *ownedSubscription) IsAsync() bool { return s.async }

func (s *ownedSubscription) Cancel() error {
	if !s.owner.admit() {
		return ErrEventBusNotStarted
	}
	defer s.owner.leave()
	if err := s.sub.Cancel(); err != nil {
		return fmt.Errorf("canceling owned subscription: %w", err)
	}
	return nil
}

func (o *ownedLifecycle) change(ctx context.Context, owner *EventBusModule, start bool) error {
	if owner != o.module {
		return ErrEngineLifecycleOwner
	}
	if !o.transition.CompareAndSwap(false, true) {
		return ErrEngineLifecycleBusy
	}
	defer o.transition.Store(false)
	if owner != nil && owner.router == nil {
		return ErrEventBusNotStarted
	}
	if len(o.pending) > 0 {
		return ErrEngineReleasePending
	}
	if start {
		if len(o.current) > 0 {
			return nil
		}
		if o.used {
			return ErrEnginePlanUsed
		}
		o.used = true
		if err := o.start(ctx); err != nil {
			return err
		}
		if owner != nil {
			owner.emitEvent(ctx, EventTypeBusStarted, map[string]interface{}{"engine": owner.config.Engine, "workers": owner.config.WorkerCount})
		}
		return nil
	}
	if len(o.current) == 0 {
		return nil
	}
	if err := o.stop(ctx); err != nil {
		return err
	}
	if owner != nil {
		owner.emitEvent(ctx, EventTypeBusStopped, map[string]interface{}{"engine": owner.config.Engine})
	}
	return nil
}

func (o *ownedLifecycle) start(ctx context.Context) error {
	acquired := make([]engineAttempt, 0, len(o.plan))
	for _, b := range o.plan {
		if err := ctx.Err(); err != nil {
			return o.release(ctx, acquired, err)
		}
		life, cancel := context.WithCancel(ctx)
		if err := life.Err(); err != nil {
			cancel()
			return o.release(ctx, acquired, err)
		}
		a := engineAttempt{binding: b, cancel: cancel, release: b.CleanupFailedStart}
		if err := b.Bus.Start(life); err != nil {
			return o.release(ctx, append(acquired, a), fmt.Errorf("starting engine %s: %w", b.Name, err))
		}
		a.release = b.Bus.Stop
		acquired = append(acquired, a)
	}
	o.mu.Lock()
	if err := ctx.Err(); err != nil {
		o.mu.Unlock()
		return o.release(ctx, acquired, err)
	}
	o.current = acquired
	if o.module != nil {
		o.module.isStarted.Store(true)
	}
	o.mu.Unlock()
	return nil
}

const ownedCleanupBudget = 30 * time.Second

func (o *ownedLifecycle) stop(ctx context.Context) error {
	ctx, finish := context.WithTimeout(ctx, ownedCleanupBudget)
	defer finish()
	o.mu.Lock()
	active := o.current
	o.current = nil
	if o.module != nil {
		o.module.isStarted.Store(false)
	}
	var drained chan struct{}
	if o.inflight > 0 {
		drained = make(chan struct{})
		o.drained = drained
	}
	o.mu.Unlock()
	if drained != nil {
		select {
		case <-drained:
		case <-ctx.Done():
			// Never race cleanup against an admitted call or claim release.
			for _, a := range active {
				a.cancel()
			}
			o.mu.Lock()
			o.pending = active
			o.mu.Unlock()
			return errors.Join(ErrEngineReleasePending, ctx.Err())
		}
	}
	return o.release(ctx, active, nil)
}

// Split a single bounded recovery budget between remaining obligations.
// A timed-out or otherwise uncertain release is never guessed or replayed.
func (o *ownedLifecycle) release(ctx context.Context, entries []engineAttempt, primary error) error {
	// Startup compensation cannot depend on the failed lifetime remaining
	// live. Ordinary Stop retains the caller's deadline, including drain time.
	base := ctx
	finish, ok := ctx.Deadline()
	if primary != nil || !ok {
		base = context.WithoutCancel(ctx)
		finish = time.Now().Add(ownedCleanupBudget)
	}
	errs := []error{primary}
	for i := len(entries) - 1; i >= 0; i-- {
		a := entries[i]
		a.cancel()
		cleanup, cancel := context.WithTimeout(base, time.Until(finish)/time.Duration(i+1))
		err := cleanup.Err()
		if err == nil {
			err = a.release(cleanup)
		}
		deadline, _ := cleanup.Deadline()
		if cause := cleanup.Err(); cause != nil {
			if !errors.Is(err, cause) {
				err = errors.Join(err, cause)
			}
		} else if !time.Now().Before(deadline) {
			err = errors.Join(err, context.DeadlineExceeded)
		}
		cancel()
		if err != nil {
			o.mu.Lock()
			o.pending = append(o.pending, a)
			o.mu.Unlock()
			errs = append(errs, fmt.Errorf("releasing engine %s: %w", a.binding.Name, err))
		}
	}
	if len(o.pending) > 0 {
		errs = append(errs, ErrEngineReleasePending)
	}
	if err := ctx.Err(); err != nil && !errors.Is(primary, err) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (o *ownedLifecycle) admit() bool {
	if o == nil {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.current) == 0 {
		return false
	}
	o.inflight++
	return true
}

func (o *ownedLifecycle) leave() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.inflight--
	if o.inflight == 0 && o.drained != nil {
		close(o.drained)
	}
}
