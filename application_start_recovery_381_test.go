package modular

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The adapter must only translate enrollment into the real opt-in builder
// option. It must never validate the graph or run lifecycle hooks itself.
// Return the real owner-mismatch sentinel independently of Start's result.
// All owners cooperate with bounded cleanup. None enroll for partial drain.
func recovery381(t *testing.T, approved map[*owner381][]*owner381, drain, stop time.Duration) (option Option, ownerMismatch error) {
	t.Helper()
	owners := make(map[Module][]Module, len(approved))
	for owner, providers := range approved {
		owners[owner] = nil
		for _, provider := range providers {
			owners[owner] = append(owners[owner], provider)
		}
	}
	return WithFailedStartRecovery(owners, drain, stop), ErrFailedStartOwnerMismatch
}

type owner381 struct {
	t                   *testing.T
	trace               *[]string
	name                string
	dependencies        []string
	provider            *owner381
	metadata            int
	initHeld, startHeld bool
	generation          context.Context
	app                 *StdApplication
	cleanup             []context.Context
	startErr, stopErr   error
	beforeFailure       func()
}

func (m *owner381) Name() string                          { m.metadata++; return m.name }
func (m *owner381) Dependencies() []string                { m.metadata++; return m.dependencies }
func (m *owner381) RequiresServices() []ServiceDependency { m.metadata++; return nil }
func (m *owner381) ProvidesServices() []ServiceProvider   { m.metadata++; return nil }

func (m *owner381) record(op string) { *m.trace = append(*m.trace, op+" "+m.name) }

func (m *owner381) Init(Application) error {
	m.record("init")
	require.False(m.t, m.initHeld)
	m.initHeld = true
	return nil
}

func (m *owner381) Start(ctx context.Context) error {
	m.record("start")
	require.True(m.t, m.initHeld)
	require.Nil(m.t, m.generation)
	require.NoError(m.t, ctx.Err())
	m.generation, m.startHeld = ctx, true
	if m.beforeFailure != nil {
		m.beforeFailure()
	}
	return m.startErr
}

func (m *owner381) cleanupContext(ctx context.Context) {
	m.t.Helper()
	require.NotNil(m.t, m.app.ctx)
	require.ErrorIs(m.t, m.app.ctx.Err(), context.Canceled)
	m.cleanup = append(m.cleanup, ctx)
	require.NoError(m.t, ctx.Err())
	deadline, ok := ctx.Deadline()
	require.True(m.t, ok)
	require.Positive(m.t, time.Until(deadline))
	require.LessOrEqual(m.t, time.Until(deadline), time.Minute)
	if m.generation != nil {
		require.ErrorIs(m.t, m.generation.Err(), context.Canceled)
	}
}

func (m *owner381) PreStop(ctx context.Context) error {
	m.record("drain")
	m.cleanupContext(ctx)
	return nil
}

// Model an actual cleanup request through the retained provider chain.
func (m *owner381) ping(ctx context.Context) []*owner381 {
	require.NoError(m.t, ctx.Err())
	require.True(m.t, m.initHeld)
	require.True(m.t, m.startHeld)
	require.ErrorIs(m.t, m.generation.Err(), context.Canceled)
	if m.provider == nil {
		return []*owner381{m}
	}
	return append([]*owner381{m}, m.provider.ping(ctx)...)
}

func (m *owner381) Stop(ctx context.Context) error {
	m.record("stop")
	m.cleanupContext(ctx)
	require.True(m.t, m.initHeld)
	if m.startHeld && m.provider != nil {
		m.provider.ping(ctx)
	}
	if m.stopErr != nil {
		return m.stopErr
	}
	m.initHeld, m.startHeld = false, false
	return nil
}

func TestFailedStartRecovery381(t *testing.T) {
	for _, mode := range []string{"missing-owner", "missing-edge", "partial", "replacement", "graph-drift"} {
		t.Run(mode, func(t *testing.T) {
			var trace []string
			makeOwner := func(name string, deps ...string) *owner381 {
				return &owner381{t: t, trace: &trace, name: name, dependencies: deps}
			}
			b, w, p, c := makeOwner("base"), makeOwner("worker", "base"), makeOwner("partial", "worker"), makeOwner("client", "partial")
			w.provider, p.provider = b, w
			approved := map[*owner381][]*owner381{b: {}, w: {b}, p: {w}, c: {}}
			switch mode {
			case "missing-owner":
				delete(approved, c)
			case "missing-edge":
				// Lexical order still places base before worker. Order alone cannot prove the edge.
				w.dependencies = nil
			}
			opt, ownerMismatch := recovery381(t, approved, time.Minute, time.Minute)
			require.Error(t, ownerMismatch)
			raw, err := NewApplication(WithLogger(nopLogger{}), WithModules(c, p, w, b), opt)
			var app *StdApplication
			if err == nil {
				app = raw.(*StdApplication)
				app.SetConfigFeeders([]Feeder{})
				for _, m := range []*owner381{b, w, p, c} {
					m.app = app
				}
				err = app.Init()
			}
			if mode == "missing-owner" || mode == "missing-edge" {
				require.Error(t, err)
				require.Empty(t, trace)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"init base", "init worker", "init partial", "init client"}, trace)
			trace = nil
			p.startErr = errors.New("partial acquisition")
			p.stopErr = errors.New("cleanup unconfirmed")
			replacement := makeOwner("worker")
			if mode == "replacement" {
				app.RegisterModule(replacement)
			}
			if mode == "graph-drift" {
				c.dependencies[0] = "absent"
			}
			baseline := replacement.metadata
			t.Cleanup(func() {
				if app.cancel != nil {
					app.cancel()
				}
			})
			metadata := func() []int { return []int{b.metadata, w.metadata, p.metadata, c.metadata} }
			var frozen []int
			switch mode {
			case "replacement":
				frozen = metadata() // Roster mismatch must short-circuit resolution.
			case "partial":
				p.beforeFailure = func() { frozen = metadata() }
			case "graph-drift":
				// The failed resolution itself reads metadata. Freeze at recovery entry.
				app.phaseChangeHook = func(_, next AppPhase) {
					if next == PhaseDraining && frozen == nil {
						frozen = metadata()
					}
				}
			}
			failure := app.Start()
			require.Equal(t, frozen, metadata())
			require.ErrorIs(t, failure, p.stopErr)
			generation := app.ctx
			require.NotNil(t, generation)
			require.ErrorIs(t, generation.Err(), context.Canceled)
			require.Equal(t, PhaseStopping, app.Phase())
			require.False(t, c.initHeld)
			require.Nil(t, c.generation)
			for _, m := range []*owner381{b, w, p} {
				require.True(t, m.initHeld)
			}
			if mode == "partial" {
				require.ErrorIs(t, failure, p.startErr)
				require.Equal(t, []string{"start base", "start worker", "start partial", "drain worker", "drain base", "stop client", "stop partial"}, trace)
				for _, m := range []*owner381{b, w, p} {
					require.Same(t, generation, m.generation)
					require.True(t, m.startHeld)
				}
				require.Len(t, w.cleanup, 1)
				require.ErrorIs(t, w.cleanup[0].Err(), context.Canceled)
				providers := p.provider.ping(t.Context())
				require.Len(t, providers, 2)
				require.Same(t, w, providers[0])
				require.Same(t, b, providers[1])
			} else {
				require.NotErrorIs(t, failure, p.startErr)
				if mode == "graph-drift" {
					require.ErrorIs(t, failure, ErrModuleDependencyMissing)
				} else {
					require.ErrorIs(t, failure, ownerMismatch)
				}
				require.Equal(t, []string{"stop client", "stop partial"}, trace)
			}
			require.Equal(t, baseline, replacement.metadata)
			trace = nil
			require.Error(t, app.Start())
			require.Empty(t, trace)
			require.Same(t, generation, app.ctx)
			require.Len(t, p.cleanup, 1)
			require.ErrorIs(t, p.cleanup[0].Err(), context.Canceled)
			p.stopErr = nil
			require.NoError(t, app.Stop())
			require.Equal(t, []string{"stop partial", "stop worker", "stop base"}, trace)
			require.Equal(t, PhaseStopped, app.Phase())
			require.Len(t, p.cleanup, 2)
			require.ErrorIs(t, p.cleanup[1].Err(), context.Canceled)
			require.Equal(t, frozen, metadata())
			for _, m := range []*owner381{b, w, p, c} {
				require.False(t, m.initHeld)
				require.False(t, m.startHeld)
			}
			trace = nil
			require.NoError(t, app.Stop())
			require.Error(t, app.Init())
			require.Error(t, app.Start())
			require.Empty(t, trace)
			require.Same(t, generation, app.ctx)
			require.Equal(t, frozen, metadata())
			require.Equal(t, baseline, replacement.metadata)
		})
	}
}
