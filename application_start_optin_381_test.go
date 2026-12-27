package modular

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Ordinary shutdown keeps the Start generation live through both hooks.
type ordinary381 struct {
	*owner381
	initErr error
}

func (m *ordinary381) Init(app Application) error {
	if m.initErr != nil {
		m.record("init")
		return m.initErr
	}
	return m.owner381.Init(app)
}

func (m *ordinary381) PreStop(ctx context.Context) error {
	m.record("drain")
	require.NoError(m.t, m.generation.Err())
	return ctx.Err()
}

func (m *ordinary381) Stop(ctx context.Context) error {
	m.record("stop")
	require.NoError(m.t, m.generation.Err())
	m.initHeld, m.startHeld = false, false
	return ctx.Err()
}

func enrolled381(t *testing.T, owners map[Module][]Module, modules ...Module) *StdApplication {
	t.Helper()
	raw, err := NewApplication(WithLogger(nopLogger{}), WithModules(modules...),
		WithFailedStartRecovery(owners, time.Minute, time.Minute))
	require.NoError(t, err)
	app := raw.(*StdApplication)
	app.SetConfigFeeders([]Feeder{})
	t.Cleanup(func() {
		if app.cancel != nil {
			app.cancel()
		}
	})
	return app
}

func TestFailedStartOptIn381(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		var trace []string
		m := &ordinary381{owner381: &owner381{t: t, trace: &trace, name: "worker"}}
		app := enrolled381(t, map[Module][]Module{m: {}}, m)
		require.NoError(t, app.Init())
		require.NoError(t, app.Start())
		require.Equal(t, PhaseRunning, app.Phase())
		require.Same(t, app.ctx, m.generation)
		require.NoError(t, app.Stop())
		require.Equal(t, []string{"init worker", "start worker", "drain worker", "stop worker"}, trace)
		require.ErrorIs(t, m.generation.Err(), context.Canceled)
		require.Equal(t, PhaseStopped, app.Phase())
	})
	t.Run("init-failure", func(t *testing.T) {
		var trace []string
		base := &owner381{t: t, trace: &trace, name: "base"}
		fail := &ordinary381{owner381: &owner381{t: t, trace: &trace, name: "worker", dependencies: []string{"base"}},
			initErr: errors.New("init failed")}
		app := enrolled381(t, map[Module][]Module{base: {}, fail: {base}}, fail, base)
		require.ErrorIs(t, app.Init(), fail.initErr)
		require.Error(t, app.Start())
		require.True(t, base.initHeld)
		require.Equal(t, []string{"init base", "init worker"}, trace)
	})
	t.Run("unrelated-release", func(t *testing.T) {
		var trace []string
		a := &owner381{t: t, trace: &trace, name: "a"}
		b := &owner381{t: t, trace: &trace, name: "b"}
		c := &owner381{t: t, trace: &trace, name: "c", dependencies: []string{"b"}, provider: b,
			startErr: errors.New("start failed"), stopErr: errors.New("still held")}
		app := enrolled381(t, map[Module][]Module{a: {}, b: {}, c: {b}}, c, b, a)
		a.app, b.app, c.app = app, app, app
		require.NoError(t, app.Init())
		err := app.Start()
		require.ErrorIs(t, err, c.startErr)
		require.ErrorIs(t, err, c.stopErr)
		require.Equal(t, []string{"init a", "init b", "init c", "start a", "start b", "start c", "drain b", "drain a", "stop c", "stop a"}, trace)
		require.False(t, a.initHeld)
		require.True(t, b.initHeld)
		trace, c.stopErr = nil, nil
		require.NoError(t, app.Stop())
		require.Equal(t, []string{"stop c", "stop b"}, trace)
	})
	for _, mode := range []string{"nonpointer", "typed-nil", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			var trace []string
			m := &owner381{t: t, trace: &trace, name: "worker"}
			modules := []Module{m, m}
			switch mode {
			case "nonpointer":
				modules = []Module{struct{ *owner381 }{m}}
			case "typed-nil":
				modules = []Module{(*owner381)(nil)}
			}
			raw, err := NewApplication(WithLogger(nopLogger{}), WithModules(modules...),
				WithFailedStartRecovery(map[Module][]Module{modules[0]: {}}, time.Minute, time.Minute))
			if err == nil {
				app := raw.(*StdApplication)
				app.SetConfigFeeders([]Feeder{})
				err = app.Init()
			}
			require.Error(t, err)
			require.Empty(t, trace)
		})
	}
}

func TestFailedStartOptIn381Boundaries(t *testing.T) {
	t.Run("reordered-edges", func(t *testing.T) {
		var trace []string
		makeOwner := func(name string, deps ...string) *ordinary381 {
			return &ordinary381{owner381: &owner381{t: t, trace: &trace, name: name, dependencies: deps}}
		}
		a, b, c := makeOwner("a"), makeOwner("b"), makeOwner("c", "a", "b")
		app := enrolled381(t, map[Module][]Module{a: {}, b: {}, c: {a, b}}, c, b, a)
		require.NoError(t, app.Init())
		c.dependencies[0], c.dependencies[1] = c.dependencies[1], c.dependencies[0]
		require.NoError(t, app.Start())
		require.Equal(t, []string{"init a", "init b", "init c", "start a", "start b", "start c"}, trace)
		require.NoError(t, app.Stop())
	})
	t.Run("changed-edge-same-order", func(t *testing.T) {
		var trace []string
		makeOwner := func(name string, deps ...string) *owner381 {
			return &owner381{t: t, trace: &trace, name: name, dependencies: deps}
		}
		a, b, c, d := makeOwner("a"), makeOwner("b"), makeOwner("c"), makeOwner("d", "a", "b")
		app := enrolled381(t, map[Module][]Module{a: {}, b: {}, c: {}, d: {a}}, d, c, b, a)
		a.app, b.app, c.app, d.app = app, app, app, app
		require.NoError(t, app.Init())
		// Change a non-borrowed edge in place. Both graphs still resolve to a,b,c,d.
		d.dependencies[1] = "c"
		require.ErrorIs(t, app.Start(), ErrFailedStartOwnerMismatch)
		require.Equal(t, []string{"init a", "init b", "init c", "init d", "stop d", "stop c", "stop b", "stop a"}, trace)
		require.Equal(t, PhaseStopped, app.Phase())
	})
	t.Run("run-after-replacement", func(t *testing.T) {
		var trace []string
		// If Run misses the mismatch, the unchanged first starter still prevents a signal wait.
		base := &owner381{t: t, trace: &trace, name: "base", startErr: errors.New("unexpected Start")}
		worker := &owner381{t: t, trace: &trace, name: "worker", dependencies: []string{"base"}, stopErr: errors.New("held")}
		app := enrolled381(t, map[Module][]Module{base: {}, worker: {base}}, worker, base)
		base.app, worker.app = app, app
		require.NoError(t, app.Init())
		replacement := &owner381{t: t, trace: &trace, name: "worker", dependencies: []string{"base"}}
		app.RegisterModule(replacement)
		baseline := replacement.metadata
		err := app.Run()
		require.ErrorIs(t, err, ErrFailedStartOwnerMismatch)
		require.ErrorIs(t, err, worker.stopErr)
		require.NotErrorIs(t, err, base.startErr)
		require.Equal(t, []string{"init base", "init worker", "stop worker"}, trace)
		require.Equal(t, PhaseStopping, app.Phase())
		require.True(t, base.initHeld)
		require.True(t, worker.initHeld)
		trace, worker.stopErr = nil, nil
		require.NoError(t, app.Stop())
		require.Equal(t, []string{"stop worker", "stop base"}, trace)
		require.False(t, worker.initHeld)
		require.False(t, base.initHeld)
		require.Equal(t, baseline, replacement.metadata)
		require.Equal(t, PhaseStopped, app.Phase())
	})
	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{"direct-parallel", WithParallelInit()},
		{"nested-reload", WithDynamicReload()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trace []string
			m := &owner381{t: t, trace: &trace, name: "worker"}
			app := enrolled381(t, map[Module][]Module{m: {}}, m)
			var base Application = app
			if tc.name == "nested-reload" {
				base = NewBaseApplicationDecorator(NewBaseApplicationDecorator(app))
			}
			_, err := NewApplication(WithBaseApplication(base), tc.opt)
			require.Error(t, err)
			require.False(t, app.parallelInit)
			require.False(t, app.dynamicReload)
			require.Empty(t, trace)
		})
	}
	t.Run("legacy-base", func(t *testing.T) {
		raw, err := NewApplication(WithLogger(nopLogger{}))
		require.NoError(t, err)
		base := raw.(*StdApplication)
		got, err := NewApplication(WithBaseApplication(base), WithParallelInit(), WithDynamicReload())
		require.NoError(t, err)
		require.Same(t, base, got)
		require.True(t, base.parallelInit)
		require.True(t, base.dynamicReload)
	})
}

// Model an ambiguous late reply. Confirmation on the next Stop is safe
// because the participant explicitly enrolled for reconciliation.
type lateOwner381 struct {
	*owner381
	attempts int
}

func (m *lateOwner381) Stop(ctx context.Context) error {
	m.attempts++
	if m.attempts == 1 {
		m.record("late")
		m.cleanupContext(ctx)
		<-ctx.Done()
		return nil
	}
	return m.owner381.Stop(ctx)
}

func TestFailedStartDeadline381(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var trace []string
		provider := &owner381{t: t, trace: &trace, name: "provider"}
		consumer := &lateOwner381{owner381: &owner381{
			t: t, trace: &trace, name: "consumer", dependencies: []string{"provider"}, provider: provider,
			startErr: errors.New("acquired before failure"),
		}}
		app := enrolled381(t, map[Module][]Module{provider: {}, consumer: {provider}}, consumer, provider)
		consumer.app, provider.app = app, app
		require.NoError(t, app.Init())
		err := app.Start()
		require.ErrorIs(t, err, consumer.startErr)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, PhaseStopping, app.Phase())
		require.Equal(t, []string{"init provider", "init consumer", "start provider", "start consumer", "drain provider", "late consumer"}, trace)
		trace = nil
		require.NoError(t, app.Stop())
		require.Equal(t, []string{"stop consumer", "stop provider"}, trace)
		require.Equal(t, PhaseStopped, app.Phase())
		require.NoError(t, app.Stop())
		require.Equal(t, 2, consumer.attempts)
	})
}
