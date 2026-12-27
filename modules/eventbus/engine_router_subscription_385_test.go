package eventbus

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A successful subscription complements the refusal probes. Mark even
// metadata reads so a cached handle cannot silently visit a released owner.
type subscription385 struct{ *handle385 }

func (h *subscription385) ID() string {
	h.trace.record("handle ID")
	return h.handle385.ID()
}

func (h *subscription385) Topic() string {
	h.trace.record("handle topic")
	return h.topic
}

func (h *subscription385) IsAsync() bool {
	h.trace.record("handle mode")
	return true
}

type origin385 struct {
	*engine385
	handle *subscription385
}

func (e *origin385) SubscribeAsync(_ context.Context, topic string, _ EventHandler) (Subscription, error) {
	e.handle = &subscription385{&handle385{trace: e.s, topic: topic}}
	return e.handle, nil
}

func (e *origin385) Unsubscribe(_ context.Context, sub Subscription) error {
	if sub != e.handle {
		return e.rejected
	}
	e.s.record("removed by " + e.name)
	return nil
}

func TestEngineRouterOwnedSubscription385(t *testing.T) {
	api := optIn385(t, "router")
	s := &trace385{escape: make(chan struct{}), first: make(chan struct{}), proceed: make(chan struct{})}
	defer close(s.escape)
	close(s.proceed)
	bindings, engines := engines385(s)
	for _, e := range engines {
		close(e.allowExit)
	}
	bindings[1].bus = &origin385{engine385: engines["B"]}
	r, err := api.router((&feeder385{source: t.Name(), kind: "custom"}).config(), bindings)
	require.NoError(t, err)
	s.startAllowed.Store(true)
	ctx := t.Context()
	require.NoError(t, r.Start(ctx))
	sub, err := r.SubscribeAsync(ctx, "probe.B", func(context.Context, Event) error { return nil })
	require.NoError(t, err)
	require.NotNil(t, sub)
	before := s.snapshot()
	require.NoError(t, r.Unsubscribe(ctx, sub))
	require.Equal(t, append(before, "removed by B"), s.snapshot())
	require.NoError(t, r.Stop(ctx))
	closed := s.snapshot()
	require.Equal(t, "probe.B", sub.Topic())
	require.Equal(t, "inert-probe.B", sub.ID())
	require.True(t, sub.IsAsync())
	require.ErrorIs(t, sub.Cancel(), ErrEventBusNotStarted)
	require.ErrorIs(t, r.Unsubscribe(ctx, sub), ErrEventBusNotStarted)
	require.Equal(t, closed, s.snapshot())
}
