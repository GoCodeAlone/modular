package eventbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GoCodeAlone/modular"
	cevent "github.com/cloudevents/sdk-go/v2/event"
	"github.com/stretchr/testify/require"
)

// Test-only adapter boundary, not a proposed public API. Supply the actual
// constructors and a synchronized read of production lifecycle state here.
// Never implement admission, compensation or pending bookkeeping in this seam.
type binding385 struct {
	name     string
	bus      EventBus
	borrowed bool
	// The sole qualified disposition for failed acquisition. No Stop fallback.
	cleanup func(context.Context) error
}

type wiring385 struct {
	router                            func(*EventBusConfig, []binding385) (*EngineRouter, error)
	module                            func([]binding385) (*EventBusModule, error)
	state                             func(*EngineRouter) (current, pending []EventBus)
	unsupportedBorrow, pendingRelease error
}

func optIn385(t *testing.T, entry string) wiring385 {
	t.Helper()
	bind := func(input []binding385) []EngineBinding {
		out := make([]EngineBinding, len(input))
		for i, b := range input {
			out[i] = EngineBinding{Name: b.name, Bus: b.bus, Owned: !b.borrowed, CleanupFailedStart: b.cleanup}
		}
		return out
	}
	api := wiring385{
		router: func(c *EventBusConfig, b []binding385) (*EngineRouter, error) {
			return NewOwnedEngineRouter(c, bind(b))
		},
		module: func(b []binding385) (*EventBusModule, error) { return NewOwnedModule(bind(b)) },
		state: func(r *EngineRouter) (current, pending []EventBus) {
			r.owned.mu.Lock()
			defer r.owned.mu.Unlock()
			for _, a := range r.owned.current {
				current = append(current, a.binding.Bus)
			}
			for _, a := range r.owned.pending {
				pending = append(pending, a.binding.Bus)
			}
			return current, pending
		},
		unsupportedBorrow: ErrBorrowedEngine,
		pendingRelease:    ErrEngineReleasePending,
	}
	if (entry == "router" && api.router == nil) || (entry != "router" && api.module == nil) ||
		api.state == nil || api.unsupportedBorrow == nil || api.pendingRelease == nil {
		t.Fatalf("MISSING WIRING #385 %s: no qualified per-instance startup contract", entry)
	}
	return api
}

type feeder385 struct {
	source, kind, lastKind string
	calls                  int
}

func (f *feeder385) config() *EventBusConfig {
	c := &EventBusConfig{Source: f.source, EventTTL: time.Hour}
	for _, name := range []string{"A", "B", "C", "D"} {
		c.Engines = append(c.Engines, EngineConfig{Name: name, Type: f.kind})
		c.Routing = append(c.Routing, RoutingRule{Topics: []string{"probe." + name}, Engine: name})
	}
	if f.lastKind != "" {
		c.Engines[3].Type = f.lastKind
	}
	c.Routing = append(c.Routing, RoutingRule{Topics: []string{"probe.*"}, Engine: "D"})
	return c
}

func (*feeder385) Feed(any) error { return nil }
func (f *feeder385) FeedWithModuleContext(dst any, name string) error {
	c, ok := dst.(*EventBusConfig)
	if !ok || c == nil || name != ModuleName {
		return fmt.Errorf("unexpected #385 section %s (%T)", name, dst)
	}
	f.calls++
	*c = *f.config()
	return nil
}

func app385(t *testing.T, m *EventBusModule, f *feeder385) *modular.StdApplication {
	t.Helper()
	require.False(t, modular.IsBaseConfigEnabled(), "requires isolated typed feeder")
	app := modular.NewStdApplication(modular.NewStdConfigProvider(&struct{}{}), slog.New(slog.DiscardHandler)).(*modular.StdApplication)
	app.SetConfigFeeders([]modular.Feeder{f})
	app.RegisterModule(m)
	return app
}

func registered385(t *testing.T, m *EventBusModule, kind string) *modular.StdApplication {
	t.Helper()
	f := &feeder385{source: t.Name(), kind: kind}
	app := app385(t, m, f)
	require.NoError(t, app.Init())
	require.Equal(t, 1, f.calls)
	cfg, err := app.GetConfigSection(ModuleName)
	require.NoError(t, err)
	require.Same(t, m.config, cfg.GetConfig())
	require.Equal(t, f.config(), m.config)
	require.Same(t, m, app.GetModule(ModuleName))
	require.NotNil(t, m.GetRouter())
	for range 2 {
		var svc *EventBusModule
		require.NoError(t, app.GetService(ServiceName, &svc))
		require.Same(t, m, svc)
		require.Same(t, m.GetRouter(), svc.GetRouter())
	}
	return app
}

// Independent runnable positive. Prove the registered typed feeder and
// identity checks work even when the new constructor is unavailable.
func TestEngineRouterLegacyRegistered385(t *testing.T) {
	m := NewModule().(*EventBusModule)
	app := registered385(t, m, "memory")
	r := m.GetRouter()
	require.ElementsMatch(t, []string{"A", "B", "C", "D"}, r.GetEngineNames())
	stopped := false
	defer func() {
		if !stopped {
			if err := app.Stop(); err != nil {
				t.Errorf("owner stop: %v", err)
			}
		}
	}()
	require.NoError(t, app.Start())
	for _, name := range []string{"A", "B", "C", "D"} {
		e := r.engines[name].(*MemoryEventBus)
		require.Same(t, m, e.module)
		require.True(t, e.isStarted.Load())
		require.NoError(t, e.ctx.Err())
		require.Equal(t, name, r.GetEngineForTopic("probe."+name))
	}
	require.Equal(t, "D", r.GetEngineForTopic("probe.other"))
	require.Equal(t, "A", r.GetEngineForTopic("other"))
	stopped = true
	require.NoError(t, app.Stop())
	for _, engine := range r.engines {
		e := engine.(*MemoryEventBus)
		require.False(t, e.isStarted.Load())
		require.ErrorIs(t, e.ctx.Err(), context.Canceled)
	}
}

type trace385 struct {
	mu                sync.Mutex
	log               []string
	escape            chan struct{}
	first, proceed    chan struct{}
	startErr, hookErr error
	startAllowed      atomic.Bool
}

type attemptKey385 struct{}

func (s *trace385) record(item string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, item)
}

func (s *trace385) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...)
}

type engine385 struct {
	name                       string
	s                          *trace385
	life                       context.Context
	held                       atomic.Bool
	startedOnce                atomic.Bool
	enteredOnce                atomic.Bool
	entered, allowExit, exited chan struct{}
	rejected                   error
}

func (e *engine385) Start(ctx context.Context) error {
	if !e.s.startAllowed.Load() || ctx.Err() != nil || ctx.Done() == nil {
		e.s.record("premature or invalid start " + e.name)
		return e.rejected
	}
	if !e.startedOnce.CompareAndSwap(false, true) {
		e.s.record("reused " + e.name)
		return e.rejected
	}
	e.held.Store(true)
	e.life = ctx
	e.s.record("acquire " + e.name)
	ready := make(chan struct{})
	go func() {
		defer close(e.exited)
		close(ready)
		select {
		case <-ctx.Done():
		case <-e.s.escape:
			return
		}
		select {
		case <-e.allowExit:
			e.s.record("exit " + e.name)
		case <-e.s.escape:
		}
	}()
	<-ready
	if e.name == "A" {
		close(e.s.first)
		select {
		case <-e.s.proceed:
		case <-e.s.escape:
			return e.rejected
		}
	}
	if e.name == "C" && e.s.startErr != nil {
		e.s.record("fail C")
		return e.s.startErr
	}
	e.s.record("ready " + e.name)
	return nil
}

func (e *engine385) Stop(ctx context.Context) error    { return e.finish(ctx, "stop") }
func (e *engine385) cleanup(ctx context.Context) error { return e.finish(ctx, "hook") }
func (e *engine385) finish(ctx context.Context, mode string) error {
	e.s.record(mode + " " + e.name)
	if !e.enteredOnce.CompareAndSwap(false, true) {
		return e.rejected
	}
	if e.life == nil || e.life.Err() != context.Canceled || ctx.Err() != nil {
		e.s.record("invalid lifetime or cleanup " + e.name)
		return e.rejected
	}
	if _, ok := ctx.Deadline(); !ok {
		e.s.record("unbounded cleanup " + e.name)
		return e.rejected
	}
	close(e.entered)
	select {
	case <-e.exited:
	case <-ctx.Done():
		return ctx.Err()
	case <-e.s.escape:
		return e.rejected
	}
	if mode == "hook" && e.name == "C" && e.s.hookErr != nil {
		e.s.record("held C")
		return e.s.hookErr
	}
	e.held.Store(false)
	e.s.record("released " + e.name)
	return nil
}

// Successful routing is observed by a deliberate, engine-specific refusal.
// It does not claim handler delivery or create any subscription.
func (e *engine385) probe(op, topic string) error {
	e.s.record(e.name + " " + op + " " + topic)
	return e.rejected
}
func (e *engine385) Publish(_ context.Context, event Event) error {
	return e.probe("publish", event.Type())
}
func (e *engine385) Subscribe(_ context.Context, topic string, _ EventHandler) (Subscription, error) {
	return nil, e.probe("subscribe", topic)
}
func (e *engine385) SubscribeAsync(_ context.Context, topic string, _ EventHandler) (Subscription, error) {
	return nil, e.probe("async", topic)
}
func (e *engine385) Unsubscribe(context.Context, Subscription) error {
	return e.probe("unsubscribe", "")
}
func (e *engine385) Topics() []string           { e.s.record("topics " + e.name); return []string{e.name} }
func (e *engine385) SubscriberCount(string) int { e.s.record("count " + e.name); return 1 }

func engines385(s *trace385) ([]binding385, map[string]*engine385) {
	var bindings []binding385
	engines := map[string]*engine385{}
	for _, name := range []string{"A", "B", "C", "D"} {
		e := &engine385{name: name, s: s, entered: make(chan struct{}), allowExit: make(chan struct{}), exited: make(chan struct{}), rejected: errors.New("route " + name)}
		engines[name] = e
		bindings = append(bindings, binding385{name: name, bus: e, cleanup: e.cleanup})
	}
	return bindings, engines
}

// No subscription is registered. Record any attempt to cancel this inert
// handle separately from calls to an engine's Unsubscribe.
type handle385 struct {
	trace *trace385
	topic string
}

func (h *handle385) Topic() string { return h.topic }
func (h *handle385) ID() string    { return "inert-" + h.topic }
func (*handle385) IsAsync() bool   { return false }
func (h *handle385) Cancel() error {
	h.trace.record("cancel " + h.topic)
	return nil
}

// Compare actual calls on both the cached router and module. No delivery
// success is inferred from a nil result or from router topology.
func probes385(t *testing.T, s *trace385, r *EngineRouter, m *EventBusModule, active map[string]*engine385) {
	t.Helper()
	ctx := context.Background()
	handler := func(context.Context, Event) error { return errors.New("unexpected handler") }
	want := s.snapshot()
	for _, route := range []struct{ topic, name string }{
		{"probe.A", "A"}, {"probe.B", "B"}, {"probe.C", "C"}, {"probe.D", "D"}, {"probe.other", "D"}, {"other", "A"},
	} {
		topic := route.topic
		rejection := ErrEventBusNotStarted
		if active != nil {
			rejection = active[route.name].rejected
		}
		event := cevent.New()
		event.SetType(topic)
		event.SetID("fixture")
		event.SetSource("fixture")
		require.NoError(t, event.SetData("application/json", "probe"))
		require.ErrorIs(t, r.Publish(ctx, event), rejection)
		sub, err := r.Subscribe(ctx, topic, handler)
		require.ErrorIs(t, err, rejection)
		require.Nil(t, sub)
		sub, err = r.SubscribeAsync(ctx, topic, handler)
		require.ErrorIs(t, err, rejection)
		require.Nil(t, sub)
		if m != nil {
			require.Same(t, r, m.GetRouter())
			require.ErrorIs(t, m.Publish(ctx, topic, "probe"), rejection)
			sub, err = m.Subscribe(ctx, topic, handler)
			require.ErrorIs(t, err, rejection)
			require.Nil(t, sub)
			sub, err = m.SubscribeAsync(ctx, topic, handler)
			require.ErrorIs(t, err, rejection)
			require.Nil(t, sub)
		}
		if active == nil {
			handle := &handle385{trace: s, topic: topic}
			require.ErrorIs(t, r.Unsubscribe(ctx, handle), ErrEventBusNotStarted)
			if m != nil {
				require.ErrorIs(t, m.Unsubscribe(ctx, handle), ErrEventBusNotStarted)
			}
			require.Equal(t, want, s.snapshot(), "closed admission reached a handle or engine")
		} else {
			one := []string{route.name + " publish " + topic, route.name + " subscribe " + topic, route.name + " async " + topic}
			want = append(want, one...)
			if m != nil {
				want = append(want, one...)
			}
		}
	}
	if active == nil {
		require.Empty(t, r.Topics())
		require.Zero(t, r.SubscriberCount("probe.A"))
		if m != nil {
			require.Empty(t, m.Topics())
			require.Zero(t, m.SubscriberCount("probe.A"))
		}
	}
	require.Equal(t, want, s.snapshot())
}

func run385(call func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return done
}

func await385(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("lifecycle did not return")
	}
	return nil
}

func gate385(t *testing.T, gate <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-gate:
	case err := <-done:
		t.Fatalf("early lifecycle return: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("missing lifecycle barrier")
	}
	synctest.Wait()
	select {
	case err := <-done:
		t.Fatalf("returned while worker still held: %v", err)
	default:
	}
}

// Each case runs in its own virtual-time bubble. The worker cannot leave
// until its actual child lifetime is canceled AND the test opens its gate.
// The escape path is failure teardown only. It never acknowledges release.
func lifecycle385(t *testing.T, api wiring385, entry, scenario string) {
	s := &trace385{escape: make(chan struct{}), first: make(chan struct{}), proceed: make(chan struct{})}
	defer close(s.escape)
	healthy, unknown := scenario == "healthy", scenario == "unknown"
	if !healthy {
		s.startErr = errors.New("C failed after acquisition")
	}
	if unknown {
		s.hookErr = errors.New("C release unresolved")
	}
	bindings, engines := engines385(s)
	f := &feeder385{source: t.Name(), kind: "custom"}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), attemptKey385{}, s))
	defer cancel()
	var m *EventBusModule
	var r *EngineRouter
	var app *modular.StdApplication
	var err error
	var start, stop func() error
	switch entry {
	case "router":
		r, err = api.router(f.config(), bindings)
		require.NoError(t, err)
		require.NotNil(t, r)
		start = func() error { return r.Start(parent) }
		stop = func() error { return r.Stop(context.Background()) }
	case "module", "registered":
		m, err = api.module(bindings)
		require.NoError(t, err)
		require.NotNil(t, m)
		if entry == "registered" {
			app = registered385(t, m, "custom")
			start, stop = app.Start, app.Stop
		} else {
			appOnly := app385(t, m, f)
			appOnly.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(f.config()))
			require.NoError(t, m.Init(appOnly))
			start = func() error { return m.Start(parent) }
			stop = func() error { return m.Stop(context.Background()) }
		}
		r = m.GetRouter()
		require.NotNil(t, r)
	}
	require.Empty(t, s.snapshot())
	require.ElementsMatch(t, []string{"A", "B", "C", "D"}, r.GetEngineNames())
	for name, e := range engines {
		require.Same(t, e, r.engines[name])
		require.Equal(t, name, r.GetEngineForTopic("probe."+name))
	}
	probes385(t, s, r, m, nil)
	s.startAllowed.Store(true)
	done := run385(start)
	gate385(t, s.first, done)
	if app != nil {
		tenant, err := app.WithTenant("fixture")
		require.NoError(t, err)
		parent = tenant.Context
	}
	require.NoError(t, parent.Err())
	require.Equal(t, []string{"acquire A"}, s.snapshot())
	probes385(t, s, r, m, nil)
	close(s.proceed)
	want := []string{"acquire A", "ready A", "acquire B", "ready B", "acquire C"}
	order := []string{"C", "B", "A"}
	if healthy {
		require.NoError(t, await385(t, done))
		want = append(want, "ready C", "acquire D", "ready D")
		require.Equal(t, want, s.snapshot())
		if m != nil {
			require.True(t, m.isStarted.Load())
		}
		current, pending := api.state(r)
		require.Empty(t, pending)
		require.Len(t, current, 4)
		for i, name := range []string{"A", "B", "C", "D"} {
			require.Same(t, engines[name], current[i])
			require.True(t, engines[name].held.Load())
			require.NoError(t, engines[name].life.Err())
		}
		probes385(t, s, r, m, engines)
		want = s.snapshot()
		order = []string{"D", "C", "B", "A"}
		done = run385(stop)
	} else {
		want = append(want, "fail C")
	}
	for i, name := range order {
		e := engines[name]
		gate385(t, e.entered, done)
		op := "stop "
		if !healthy && i == 0 {
			op = "hook "
		}
		want = append(want, op+name)
		require.Equal(t, want, s.snapshot())
		require.NoError(t, parent.Err())
		if app == nil {
			require.Same(t, s, e.life.Value(attemptKey385{}), "child lost Start parent")
		}
		require.ErrorIs(t, e.life.Err(), context.Canceled)
		require.True(t, e.held.Load())
		for _, earlier := range order[i+1:] {
			require.NoError(t, engines[earlier].life.Err(), "canceled early %s", earlier)
		}
		probes385(t, s, r, m, nil)
		close(e.allowExit)
		want = append(want, "exit "+name)
		if unknown && name == "C" {
			want = append(want, "held C")
		} else {
			want = append(want, "released "+name)
		}
	}
	err = await385(t, done)
	s.startAllowed.Store(false)
	if healthy {
		require.NoError(t, err)
	} else {
		require.ErrorIs(t, err, s.startErr)
		if unknown {
			require.ErrorIs(t, err, s.hookErr)
		}
		require.NoError(t, parent.Err(), "local cleanup must precede root Stop")
		require.Nil(t, engines["D"].life)
	}
	check := func() {
		t.Helper()
		require.Equal(t, want, s.snapshot())
		if m != nil {
			require.False(t, m.isStarted.Load())
		}
		for _, name := range order {
			select {
			case <-engines[name].exited:
			default:
				t.Fatalf("worker %s still active", name)
			}
			require.Equal(t, unknown && name == "C", engines[name].held.Load())
		}
		current, pending := api.state(r)
		require.Empty(t, current)
		if unknown {
			require.Len(t, pending, 1)
			require.Same(t, engines["C"], pending[0])
		} else {
			require.Empty(t, pending)
		}
		probes385(t, s, r, m, nil)
	}
	check()
	if !healthy {
		if unknown {
			// Never assume a second root Start is supported.
			retry := start
			if app != nil {
				retry = func() error { return m.Start(parent) }
			}
			require.ErrorIs(t, await385(t, run385(retry)), api.pendingRelease)
			check()
		}
		err = await385(t, run385(stop))
		if unknown {
			require.ErrorIs(t, err, api.pendingRelease)
		} else {
			require.NoError(t, err)
		}
		check()
	}
	if app != nil {
		require.ErrorIs(t, parent.Err(), context.Canceled)
	} else {
		require.NoError(t, parent.Err())
	}
}

// Future qualification also requires an independent process timeout
// (go test -timeout). Virtual timers cannot bound a blocked sync.Mutex.
func TestEngineRouterRecovery385(t *testing.T) {
	for _, entry := range []string{"router", "module", "registered"} {
		for _, scenario := range []string{"healthy", "partial", "unknown"} {
			t.Run(entry+"/"+scenario, func(t *testing.T) {
				api := optIn385(t, entry)
				synctest.Test(t, func(t *testing.T) { lifecycle385(t, api, entry, scenario) })
			})
		}
	}
}

// The wrapper observes even idempotent lifecycle calls. The raw rows
// separately exercise the concrete memory types used by SetModuleReference.
type counted385 struct {
	EventBus
	starts, stops atomic.Int32
}

func (b *counted385) Start(ctx context.Context) error { b.starts.Add(1); return b.EventBus.Start(ctx) }
func (b *counted385) Stop(ctx context.Context) error  { b.stops.Add(1); return b.EventBus.Stop(ctx) }

func raw385(t *testing.T) (*MemoryEventBus, *DurableMemoryEventBus) {
	t.Helper()
	d, err := NewDurableMemoryEventBus(nil)
	require.NoError(t, err)
	return NewMemoryEventBus(&EventBusConfig{MaxEventQueueSize: 1, WorkerCount: 1, RetentionDays: 1}), d.(*DurableMemoryEventBus)
}

func TestEngineRouterLegacyAttachment385(t *testing.T) {
	mem, durable := raw385(t)
	r := &EngineRouter{engines: map[string]EventBus{"memory": mem, "durable": durable}}
	m := NewModule().(*EventBusModule)
	r.SetModuleReference(m)
	require.Same(t, m, mem.module)
	require.Same(t, m, durable.module)
}

func borrowed385(t *testing.T, api wiring385, entry, kind string, running bool) {
	owner, cancel := context.WithCancel(context.Background())
	defer cancel()
	sentinel := NewModule().(*EventBusModule)
	mem, durable := raw385(t)
	mem.SetModule(sentinel)
	durable.SetModule(sentinel)
	counted := &counted385{EventBus: mem}
	var bus EventBus = counted
	state := func() (*EventBusModule, context.Context, bool) { return mem.module, mem.ctx, mem.isStarted.Load() }
	switch kind {
	case "memory":
		bus = mem
	case "durable-memory":
		bus = durable
		state = func() (*EventBusModule, context.Context, bool) {
			return durable.module, durable.ctx, durable.isStarted.Load()
		}
	}
	var life context.Context
	checkIdle := func() {
		t.Helper()
		module, ctx, active := state()
		require.Same(t, sentinel, module)
		require.Nil(t, ctx)
		require.False(t, active)
		require.NoError(t, owner.Err())
		if kind == "custom" {
			require.Zero(t, counted.starts.Load())
			require.Zero(t, counted.stops.Load())
		}
	}
	startOwner := func() {
		t.Helper()
		require.NoError(t, bus.Start(owner))
		module, ctx, active := state()
		life = ctx
		require.Same(t, sentinel, module)
		require.True(t, active)
		require.NotNil(t, life)
		require.NoError(t, life.Err())
	}
	defer func() {
		// If rejection unexpectedly started an idle engine, still stop
		// it on the failing path so a memory worker cannot leak.
		if _, _, active := state(); life == nil && !active {
			return
		}
		ctx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if err := bus.Stop(ctx); err != nil {
			t.Errorf("independent owner stop: %v", err)
		}
		module, _, active := state()
		if module != sentinel || active || life == nil || life.Err() != context.Canceled || owner.Err() != nil {
			t.Error("owner lost shutdown control")
		}
		if kind == "custom" && (counted.starts.Load() != 1 || counted.stops.Load() != 1) {
			t.Error("unexpected borrowed lifecycle call")
		}
	}()
	checkIdle()
	if running {
		startOwner()
	}
	s := &trace385{escape: make(chan struct{}), first: make(chan struct{}), proceed: make(chan struct{})}
	defer close(s.escape)
	bindings, _ := engines385(s)
	// Put the borrowed engine last. Invalid ownership must be caught
	// before any prior entry starts, even if the owner is ready.
	bindings[3] = binding385{name: "D", bus: bus, borrowed: true, cleanup: func(context.Context) error { s.record("foreign hook"); return nil }}
	f := &feeder385{source: t.Name(), kind: "custom", lastKind: kind}
	var err error
	if entry == "router" {
		var r *EngineRouter
		r, err = api.router(f.config(), bindings)
		require.Nil(t, r)
	} else {
		var m *EventBusModule
		m, err = api.module(bindings)
		if err == nil {
			require.NotNil(t, m)
			app := app385(t, m, f)
			if entry == "registered" {
				err = app.Init()
				require.Equal(t, 1, f.calls)
				cfg, getErr := app.GetConfigSection(ModuleName)
				require.NoError(t, getErr)
				require.Equal(t, f.config(), cfg.GetConfig())
			} else {
				app.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(f.config()))
				err = m.Init(app)
			}
			require.Nil(t, m.GetRouter())
		}
	}
	require.ErrorIs(t, err, api.unsupportedBorrow)
	require.Empty(t, s.snapshot())
	if !running {
		// A running engine's idempotent Start can mask an unwanted call.
		// Its idle twin must remain pristine until the owner's first Start.
		checkIdle()
		startOwner()
	}
	module, same, active := state()
	require.Same(t, sentinel, module)
	require.Same(t, life, same)
	require.True(t, active)
	require.NoError(t, owner.Err())
	require.NoError(t, life.Err())
	if kind == "custom" {
		require.Equal(t, int32(1), counted.starts.Load())
		require.Zero(t, counted.stops.Load())
	}
}

func TestEngineRouterRejectBorrowed385(t *testing.T) {
	for _, entry := range []string{"router", "module", "registered"} {
		for _, kind := range []string{"custom", "memory", "durable-memory"} {
			for _, initial := range []string{"running", "idle"} {
				t.Run(entry+"/"+kind+"/"+initial, func(t *testing.T) {
					api := optIn385(t, entry)
					borrowed385(t, api, entry, kind, initial == "running")
				})
			}
		}
	}
}
