package eventbus

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type heldCall385 struct {
	*engine385
	enteredCall, returnCall chan struct{}
}

func (e *heldCall385) SubscriberCount(string) int {
	close(e.enteredCall)
	select {
	case <-e.returnCall:
	case <-e.s.escape:
	}
	return 1
}

func TestEngineRouterDrain385(t *testing.T) {
	for _, scenario := range []string{"complete", "deadline"} {
		t.Run(scenario, func(t *testing.T) {
			api := optIn385(t, "router")
			synctest.Test(t, func(t *testing.T) {
				s := &trace385{escape: make(chan struct{}), first: make(chan struct{}), proceed: make(chan struct{})}
				defer close(s.escape)
				close(s.proceed)
				bindings, engines := engines385(s)
				for _, e := range engines {
					close(e.allowExit)
				}
				held := &heldCall385{engines["A"], make(chan struct{}), make(chan struct{})}
				bindings[0].bus = held
				f := &feeder385{source: t.Name(), kind: "custom"}
				r, err := api.router(f.config(), bindings)
				require.NoError(t, err)
				s.startAllowed.Store(true)
				require.NoError(t, r.Start(t.Context()))
				count := make(chan int, 1)
				go func() { count <- r.SubscriberCount("probe.A") }()
				synctest.Wait()
				select {
				case <-held.enteredCall:
				default:
					t.Fatal("subscriber count never entered A")
				}

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				stop := run385(func() error { return r.Stop(ctx) })
				synctest.Wait()
				select {
				case err := <-stop:
					t.Fatalf("Stop returned before drain: %v", err)
				default:
				}
				require.Empty(t, r.Topics())
				for _, e := range engines {
					require.False(t, e.enteredOnce.Load(), "release raced admitted call")
				}
				if scenario == "deadline" {
					err := await385(t, stop)
					require.ErrorIs(t, err, context.DeadlineExceeded)
					require.ErrorIs(t, err, api.pendingRelease)
					// Worker exit is observable independently of both the stuck
					// call and the teardown escape. It cannot confirm release.
					synctest.Wait()
					for name, e := range engines {
						require.ErrorIs(t, e.life.Err(), context.Canceled, name)
						select {
						case <-e.exited:
						default:
							t.Fatalf("worker %s still running after drain timeout", name)
						}
					}
				}
				close(held.returnCall)
				require.Equal(t, 4, <-count)
				if scenario == "complete" {
					require.NoError(t, await385(t, stop))
				} else {
					require.ErrorIs(t, r.Stop(t.Context()), api.pendingRelease)
				}
				current, pending := api.state(r)
				require.Empty(t, current)
				for _, e := range engines {
					require.Equal(t, scenario == "complete", e.enteredOnce.Load())
					require.Equal(t, scenario == "deadline", e.held.Load())
				}
				if scenario == "complete" {
					require.Empty(t, pending)
				} else {
					require.Len(t, pending, 4, "late return cannot confirm cleanup")
				}
			})
		})
	}
}
