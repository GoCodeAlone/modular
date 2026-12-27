package eventbus

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

func TestEngineRouterCancellation385(t *testing.T) {
	for _, when := range []string{"before-start", "during-A"} {
		t.Run(when, func(t *testing.T) {
			api := optIn385(t, "router")
			synctest.Test(t, func(t *testing.T) {
				s := &trace385{escape: make(chan struct{}), first: make(chan struct{}), proceed: make(chan struct{})}
				defer close(s.escape)
				bindings, engines := engines385(s)
				f := &feeder385{source: t.Name(), kind: "custom"}
				r, err := api.router(f.config(), bindings)
				require.NoError(t, err)
				require.NotNil(t, r)
				require.Empty(t, s.snapshot())
				parent, cancel := context.WithCancel(context.Background())
				defer cancel()
				if when == "before-start" {
					cancel()
				}
				s.startAllowed.Store(true)
				done := run385(func() error { return r.Start(parent) })
				var want []string
				if when == "during-A" {
					a := engines["A"]
					gate385(t, s.first, done)
					require.NoError(t, a.life.Err())
					require.True(t, a.held.Load())
					cancel()
					// A still owns an in-flight Start. Cancellation alone cannot
					// complete the attempt or authorize another acquisition.
					gate385(t, s.first, done)
					require.Equal(t, []string{"acquire A"}, s.snapshot())
					probes385(t, s, r, nil, nil)
					close(s.proceed) // A returns nil despite cancellation.
					gate385(t, a.entered, done)
					want = []string{"acquire A", "ready A", "stop A"}
					require.Equal(t, want, s.snapshot())
					require.ErrorIs(t, a.life.Err(), context.Canceled)
					require.True(t, a.held.Load())
					probes385(t, s, r, nil, nil)
					close(a.allowExit)
					want = append(want, "exit A", "released A")
				}
				require.ErrorIs(t, await385(t, done), context.Canceled)
				for name, engine := range engines {
					require.Equal(t, when == "during-A" && name == "A", engine.startedOnce.Load(), name)
					require.False(t, engine.held.Load(), name)
				}
				current, pending := api.state(r)
				require.Empty(t, current)
				require.Empty(t, pending)
				probes385(t, s, r, nil, nil)
				require.Equal(t, want, s.snapshot())
				require.NoError(t, await385(t, run385(func() error { return r.Stop(context.Background()) })))
				require.Equal(t, want, s.snapshot(), "later Stop must not repeat cleanup")
			})
		})
	}
}
