package modular

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// These probes model separate Init and Start acquisitions with no real workers.
// The failing starter acquires before returning its error. A failed Stop in this
// fixture retains the acquisitions until another cleanup attempt.
type startupProbe struct {
	testModule
	trace                       *[]string
	initHeld                    bool
	starts                      []context.Context
	startErr, drainErr, stopErr error
}

func (m *startupProbe) Init(Application) error {
	*m.trace = append(*m.trace, "init "+m.name)
	m.initHeld = true
	return nil
}

func (m *startupProbe) Start(ctx context.Context) error {
	*m.trace = append(*m.trace, "start "+m.name)
	m.starts = append(m.starts, ctx)
	return m.startErr
}

func (m *startupProbe) PreStop(context.Context) error {
	*m.trace = append(*m.trace, "drain "+m.name)
	return m.drainErr
}

func (m *startupProbe) Stop(context.Context) error {
	*m.trace = append(*m.trace, "stop "+m.name)
	if m.stopErr == nil {
		m.initHeld = false
		m.starts = nil
	}
	return m.stopErr
}

// Characterize current behavior for compatibility review. These observations
// do not prescribe rollback, retry admission, or ownership after a failure.
func TestApplicationStartFailureCharacterization(t *testing.T) {
	for _, scenario := range []string{"later-stop", "retry-start", "dependency-resolution"} {
		t.Run(scenario, func(t *testing.T) {
			var trace []string
			probe := func(name string, dependencies ...string) *startupProbe {
				return &startupProbe{testModule: testModule{name: name, dependencies: dependencies}, trace: &trace}
			}
			base := probe("base")
			worker := probe("worker", "base")
			partial := probe("partial", "worker")
			client := probe("client", "partial")
			chain := []*startupProbe{base, worker, partial, client}
			raw, err := NewApplication(WithLogger(nopLogger{}), WithModules(client, partial, worker, base))
			require.NoError(t, err)
			app := raw.(*StdApplication)
			app.SetConfigFeeders([]Feeder{})
			app.phaseChangeHook = func(_, next AppPhase) { trace = append(trace, next.String()) }
			checkTrace := func(want ...string) {
				t.Helper()
				require.Equal(t, want, trace)
				trace = nil
			}
			checkHeld := func(m *startupProbe, initHeld bool, starts ...context.Context) {
				t.Helper()
				require.Equal(t, initHeld, m.initHeld, "%s Init ownership", m.name)
				require.Len(t, m.starts, len(starts), "%s Start acquisitions", m.name)
				for i, ctx := range starts {
					require.Same(t, ctx, m.starts[i], "%s Start context %d", m.name, i)
				}
			}
			checkShutdown := func() {
				t.Helper()
				checkTrace("draining", "drain client", "drain partial", "drain worker", "drain base",
					"stopping", "stop client", "stop partial", "stop worker", "stop base", "stopped")
				require.Equal(t, PhaseStopped, app.Phase())
			}

			require.NoError(t, app.Init())
			checkTrace("initializing", "init base", "init worker", "init partial", "init client", "initialized")
			require.Equal(t, PhaseInitialized, app.Phase())
			for _, m := range chain {
				checkHeld(m, true)
			}

			if scenario == "dependency-resolution" {
				// Change only the probe's reported dependency after successful Init.
				client.dependencies = []string{"absent"}
				require.ErrorIs(t, app.Start(), ErrModuleDependencyMissing)
				require.NotNil(t, app.cancel)
				t.Cleanup(app.cancel)
				ctx := app.ctx
				require.NotNil(t, ctx)
				checkTrace("starting")
				require.Equal(t, PhaseStarting, app.Phase())
				require.NoError(t, ctx.Err())
				require.ErrorIs(t, app.Stop(), ErrModuleDependencyMissing)
				checkTrace("draining")
				require.Equal(t, PhaseDraining, app.Phase())
				require.NoError(t, ctx.Err())
				for _, m := range chain {
					checkHeld(m, true)
				}

				client.dependencies = []string{"partial"}
				require.NoError(t, app.Stop())
				checkShutdown()
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				for _, m := range chain {
					checkHeld(m, false)
				}
				return
			}

			partial.startErr = ErrModuleStartFailed
			if scenario == "later-stop" {
				client.drainErr = errors.New("client drain")
				partial.stopErr = errors.New("partial cleanup")
				worker.stopErr = ErrModuleStopFailed
			}
			startErr := app.Start()
			require.ErrorIs(t, startErr, ErrModuleStartFailed)
			require.ErrorContains(t, startErr, "partial")
			require.NotNil(t, app.cancel)
			t.Cleanup(app.cancel)
			first := app.ctx
			require.NotNil(t, first)
			checkTrace("starting", "start base", "start worker", "start partial")
			require.Equal(t, PhaseStarting, app.Phase())
			require.NoError(t, first.Err())
			checkHeld(base, true, first)
			checkHeld(worker, true, first)
			checkHeld(partial, true, first)
			checkHeld(client, true)

			if scenario == "retry-start" {
				partial.startErr = nil
				require.NoError(t, app.Start())
				require.NotNil(t, app.cancel)
				t.Cleanup(app.cancel)
				second := app.ctx
				require.NotNil(t, second)
				checkTrace("starting", "start base", "start worker", "start partial", "start client", "running")
				require.Equal(t, PhaseRunning, app.Phase())
				require.NotSame(t, first, second)
				require.NoError(t, first.Err())
				require.NoError(t, second.Err())
				checkHeld(base, true, first, second)
				checkHeld(worker, true, first, second)
				checkHeld(partial, true, first, second)
				checkHeld(client, true, second)
				require.NoError(t, app.Stop())
				checkShutdown()
				require.ErrorIs(t, second.Err(), context.Canceled)
				require.NoError(t, first.Err())
			} else {
				// A later caller-initiated Stop is distinct from Start rollback.
				require.NotErrorIs(t, startErr, partial.stopErr)
				require.NotErrorIs(t, startErr, worker.stopErr)
				require.NotErrorIs(t, startErr, client.drainErr)
				stopErr := app.Stop()
				checkShutdown()
				require.ErrorIs(t, stopErr, worker.stopErr)
				require.NotErrorIs(t, stopErr, partial.stopErr)
				require.NotErrorIs(t, stopErr, client.drainErr)
				require.ErrorIs(t, first.Err(), context.Canceled)
				checkHeld(base, false)
				checkHeld(worker, true, first)
				checkHeld(partial, true, first)
				checkHeld(client, false)

				client.drainErr, partial.stopErr, worker.stopErr = nil, nil, nil
				require.NoError(t, app.Stop())
				checkShutdown()
			}
			for _, m := range chain {
				checkHeld(m, false)
			}
		})
	}
}
