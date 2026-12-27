package eventbus

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

// Start and Stop each range over a map. Inject failures by callback position,
// never by engine name or the order in which engines were configured.
type partialStartTrace struct {
	starts, stops []string
	startErr      error
	stopErrors    []error
}

type partialStartEngine struct {
	name      string
	trace     *partialStartTrace
	held      int // synthetic acquisitions, including one before the failed Start
	admission []string
	rejected  error
}

func (e *partialStartEngine) Start(context.Context) error {
	e.trace.starts = append(e.trace.starts, e.name)
	e.held++
	if len(e.trace.starts) == 3 {
		return e.trace.startErr
	}
	return nil
}

func (e *partialStartEngine) Stop(context.Context) error {
	i := len(e.trace.stops)
	e.trace.stops = append(e.trace.stops, e.name)
	if i < len(e.trace.stopErrors) {
		return e.trace.stopErrors[i]
	}
	e.held = 0
	return nil
}

// Report routing separately from delivery. The fixture always declines work.
func (e *partialStartEngine) Publish(context.Context, Event) error {
	e.admission = append(e.admission, "publish")
	return e.rejected
}

func (e *partialStartEngine) Subscribe(context.Context, string, EventHandler) (Subscription, error) {
	e.admission = append(e.admission, "subscribe")
	return nil, e.rejected
}

func (e *partialStartEngine) SubscribeAsync(context.Context, string, EventHandler) (Subscription, error) {
	e.admission = append(e.admission, "async")
	return nil, e.rejected
}

func (e *partialStartEngine) Unsubscribe(context.Context, Subscription) error { return e.rejected }
func (e *partialStartEngine) Topics() []string                                { return nil }
func (e *partialStartEngine) SubscriberCount(string) int                      { return 0 }

// Characterize current behavior only. The fixture's acquisition and release
// choices do not establish who should clean up a failed Start.
func TestEngineRouterPartialStartCharacterization(t *testing.T) {
	names := []string{"north", "east", "south", "west"}
	for _, scenario := range []string{"explicit router cleanup", "module retry"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			trace := &partialStartTrace{startErr: errors.New("third start failed after acquisition")}
			cfg := &EventBusConfig{Source: "test"}
			router := &EngineRouter{engines: make(map[string]EventBus)}
			for _, name := range names {
				cfg.Engines = append(cfg.Engines, EngineConfig{Name: name, Type: "custom"})
				cfg.Routing = append(cfg.Routing, RoutingRule{Topics: []string{name}, Engine: name})
				router.engines[name] = &partialStartEngine{name: name, trace: trace, rejected: errors.New(name)}
			}
			router.routing = cfg.Routing
			router.defaultEngine = cfg.GetDefaultEngine()
			m := &EventBusModule{config: cfg, router: router, logger: slog.New(slog.DiscardHandler)}

			err := m.Start(ctx)
			require.ErrorIs(t, err, trace.startErr)
			require.Len(t, trace.starts, 3)
			require.ErrorContains(t, err, "failed to start engine "+trace.starts[2])
			require.False(t, m.isStarted.Load())
			require.Empty(t, trace.stops)

			// Stop on a module that never reported started is a no-op.
			require.NoError(t, m.Stop(ctx))
			require.Empty(t, trace.stops)
			held := make(map[string]int)
			for _, name := range trace.starts {
				require.Zero(t, held[name], "duplicate start of %s", name)
				held[name] = 1
			}
			handler := func(context.Context, Event) error { return nil }
			for _, name := range names {
				e := router.engines[name].(*partialStartEngine)
				require.Equal(t, held[name], e.held, "held by %s after failed start", name)
				// Even the failed and unreached engines receive routed calls.
				require.ErrorIs(t, m.Publish(ctx, name, "probe"), e.rejected)
				_, err = m.Subscribe(ctx, name, handler)
				require.ErrorIs(t, err, e.rejected)
				_, err = m.SubscribeAsync(ctx, name, handler)
				require.ErrorIs(t, err, e.rejected)
				require.Equal(t, []string{"publish", "subscribe", "async"}, e.admission)
			}

			if scenario == "explicit router cleanup" {
				require.NoError(t, router.Stop(ctx))
				require.ElementsMatch(t, names, trace.stops)
			} else {
				require.NoError(t, m.Start(ctx))
				require.True(t, m.isStarted.Load())
				require.ElementsMatch(t, names, trace.starts[3:])
				require.Empty(t, trace.stops)
				for _, name := range names {
					require.Equal(t, held[name]+1, router.engines[name].(*partialStartEngine).held, "held by %s after retry", name)
				}

				// Stop visits every engine, returning only the last failure.
				trace.stopErrors = []error{errors.New("first stop"), errors.New("second stop")}
				err = m.Stop(ctx)
				require.ElementsMatch(t, names, trace.stops)
				require.ErrorIs(t, err, trace.stopErrors[1])
				require.NotErrorIs(t, err, trace.stopErrors[0])
				require.ErrorContains(t, err, "failed to stop engine "+trace.stops[1])
				require.True(t, m.isStarted.Load())
				require.NoError(t, m.Start(ctx))
				require.Len(t, trace.starts, 7)
				for i, name := range trace.stops {
					want := 0
					if i < len(trace.stopErrors) {
						want = held[name] + 1
					}
					require.Equal(t, want, router.engines[name].(*partialStartEngine).held, "held by %s after stop error", name)
				}

				require.NoError(t, m.Stop(ctx))
				require.ElementsMatch(t, names, trace.stops[4:])
				require.False(t, m.isStarted.Load())
			}
			for _, name := range names {
				require.Zero(t, router.engines[name].(*partialStartEngine).held, "held by %s after cleanup", name)
			}
		})
	}
}
