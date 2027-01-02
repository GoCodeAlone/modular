package eventbus

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

// The actual generation owner and retention timer loop are shared by public
// Start and this barrier-wrapped retention operation. A timer callback already
// in flight is part of the same Stop flight; it cannot be abandoned or rearm
// a successor after a caller times out.
func TestMemoryLifecycleContractRetentionFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("block")
		ctx := context.Background()
		entered, release := make(chan struct{}), make(chan struct{})
		closeGate := sync.OnceFunc(func() { close(release) })
		defer func() { closeGate(); require.NoError(t, lifecycleStop(bus)) }()
		calls := 0
		require.NoError(t, bus.startGeneration(ctx, func() {
			calls++
			close(entered)
			<-release
			bus.cleanupOldEvents()
		}))
		oldTimer := bus.retentionTimer
		oldTimer.Reset(0)
		<-entered
		require.ErrorIs(t, lifecycleStop(bus), ErrEventBusShutdownTimeout)
		firstFlight := bus.stopDone
		require.NotNil(t, firstFlight)
		require.ErrorIs(t, lifecycleStop(bus), ErrEventBusShutdownTimeout)
		require.Equal(t, firstFlight, bus.stopDone, "repeated Stop replaced the owned completion")
		require.ErrorIs(t, bus.Start(ctx), ErrEventBusShutdownTimeout)
		select {
		case <-firstFlight:
			t.Fatal("cleanup certified while retention callback was active")
		default:
		}
		closeGate()
		require.NoError(t, lifecycleStop(bus))
		synctest.Wait()
		require.Equal(t, 1, calls)
		select {
		case <-firstFlight:
		default:
			t.Fatal("retained generation completion never closed")
		}
		require.False(t, oldTimer.Stop(), "settled generation timer remained armed")
		require.NoError(t, bus.Start(ctx))
		require.NotSame(t, oldTimer, bus.retentionTimer)
		require.NoError(t, lifecycleStop(bus))
	})
}
