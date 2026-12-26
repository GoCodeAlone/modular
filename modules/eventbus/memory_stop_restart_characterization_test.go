package eventbus

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// Characterize current admission and accounting across a timed-out Stop.
// Retaining a registration without its listener is not a restart guarantee.
func TestMemoryEventBusStopRestartCharacterization(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const topic = "memory.restart"
		// The registered memory factory does not forward DeliveryMode.
		bus := NewMemoryEventBus(&EventBusConfig{
			MaxEventQueueSize:      16,
			DefaultEventBufferSize: 1,
			WorkerCount:            1,
			DeliveryMode:           "block",
			RetentionDays:          1,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		pubCtx, cancelPublish := context.WithCancel(ctx)
		gate := make(chan struct{})
		release := sync.OnceFunc(func() { close(gate) })
		defer func() {
			cancelPublish()
			release()
			cleanup, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			require.NoError(t, bus.Stop(cleanup))
		}()
		require.NoError(t, bus.Start(ctx))

		var handlerCtx context.Context
		var originalIDs []string
		sub, err := bus.Subscribe(ctx, topic, func(c context.Context, event Event) error {
			handlerCtx = c
			originalIDs = append(originalIDs, event.ID())
			<-gate
			return nil
		})
		require.NoError(t, err)
		original := sub.(*memorySubscription)
		first, buffered := evt112(topic), evt112(topic)
		require.NoError(t, bus.Publish(ctx, first))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, originalIDs)
		require.NoError(t, handlerCtx.Err())
		require.NoError(t, bus.Publish(ctx, buffered))
		require.Len(t, original.eventCh, 1)

		published := make(chan error, 1)
		go func() { published <- bus.Publish(pubCtx, evt112(topic)) }()
		synctest.Wait()
		require.Empty(t, published, "third publish must block on the full buffer")

		deadline, stopTimer := context.WithTimeout(ctx, time.Second)
		defer stopTimer()
		require.ErrorIs(t, bus.Stop(deadline), ErrEventBusShutdownTimeout)
		synctest.Wait()
		require.ErrorIs(t, deadline.Err(), context.DeadlineExceeded)
		require.ErrorIs(t, handlerCtx.Err(), context.Canceled)
		select {
		case <-original.finished:
			t.Fatal("listener exited while its handler was held")
		default:
		}
		require.Empty(t, published, "bus cancellation did not cancel the publisher")

		// Admission remains open. Both sends to the full buffer report nil
		// and count as drops when their own publishing contexts expire.
		require.NoError(t, bus.Publish(deadline, evt112(topic)))
		cancelPublish()
		synctest.Wait()
		select {
		case err := <-published:
			require.NoError(t, err)
		default:
			t.Fatal("publisher still blocked after caller cancellation")
		}
		delivered, dropped := bus.Stats()
		require.Zero(t, delivered)
		require.Equal(t, uint64(2), dropped)

		release()
		require.NoError(t, bus.Stop(ctx))
		synctest.Wait() // Let the timed-out Stop's waiter exit before reusing the bus.
		requireFinished := func(s Subscription) {
			t.Helper()
			select {
			case <-s.(*memorySubscription).finished:
			default:
				t.Fatalf("listener %s still active after Stop", s.ID())
			}
		}
		requireFinished(sub)
		require.Empty(t, original.eventCh)
		require.ErrorIs(t, bus.Publish(ctx, evt112(topic)), ErrEventBusNotStarted)
		// Cancellation and a buffered receive can both be ready. Check actual
		// callbacks against Stats without choosing which select arm wins.
		require.Contains(t, [][]string{{first.ID()}, {first.ID(), buffered.ID()}}, originalIDs)
		delivered, dropped = bus.Stats()
		require.EqualValues(t, len(originalIDs), delivered)
		require.Equal(t, uint64(4), delivered+dropped)
		beforeRestart := slices.Clone(originalIDs)

		require.NoError(t, bus.Start(ctx))
		require.Equal(t, 1, bus.SubscriberCount(topic))
		require.Equal(t, []string{topic}, bus.Topics())
		var freshIDs []string
		fresh, err := bus.Subscribe(ctx, topic, func(_ context.Context, event Event) error {
			freshIDs = append(freshIDs, event.ID())
			return nil
		})
		require.NoError(t, err)
		require.NotEqual(t, sub.ID(), fresh.ID())
		require.Equal(t, 2, bus.SubscriberCount(topic))
		restarted := evt112(topic)
		require.NoError(t, bus.Publish(ctx, restarted))
		synctest.Wait()
		require.NoError(t, bus.Stop(ctx))
		requireFinished(fresh)
		require.Equal(t, beforeRestart, originalIDs)
		require.Equal(t, []string{restarted.ID()}, freshIDs)

		// Two registrations matched, but one copy is still queued after Stop
		// and absent from both counters. Inspect it only after quiescence.
		afterDelivered, afterDropped := bus.Stats()
		require.Equal(t, delivered+1, afterDelivered)
		require.Equal(t, dropped, afterDropped)
		select {
		case pending := <-original.eventCh:
			require.Equal(t, restarted.ID(), pending.ID())
		default:
			t.Fatal("expected one unaccounted copy in the retained registration")
		}
	})
}
