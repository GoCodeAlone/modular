package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GoCodeAlone/modular/statetest"
	"github.com/stretchr/testify/require"
)

// These are desired memory-engine contracts, not a characterization of the
// current broken behavior or a claim about other engines/the module router.
// All waits use actual callback barriers and virtual time; no broker is used.
func lifecycleMemoryBus(mode string) *MemoryEventBus {
	return NewMemoryEventBus(&EventBusConfig{
		MaxEventQueueSize: 16, DefaultEventBufferSize: 1, WorkerCount: 1,
		DeliveryMode: mode, PublishBlockTimeout: time.Second, RetentionDays: 1,
	})
}

func lifecycleStop(bus *MemoryEventBus) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return bus.Stop(ctx)
}

func lifecycleNotRunning(err error) bool { return errors.Is(err, ErrEventBusNotStarted) }
func lifecyclePending(err error) bool    { return errors.Is(err, ErrEventBusShutdownTimeout) }

// A publish interrupted by the caller, bus generation or exact subscription
// cannot claim success. Partial fanout may already have happened; its caller
// must not blindly replay all recipients. No new exported sentinel is needed.
func lifecycleInterrupted(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || lifecycleNotRunning(err)
}

type lifecycleMatrixEvidence struct {
	ContextID          string
	Canceled           bool
	Topics             []string
	Subscribers        int
	HistoryIDs         []string
	Delivered, Dropped uint64
	HandlerIDs         []string
	Held               bool
}

func memoryLifecycleAdapter() statetest.Adapter {
	return statetest.Adapter{Name: "real memory eventbus", Setup: func(state string) (statetest.Driver, error) {
		bus := lifecycleMemoryBus("block")
		release := make(chan struct{})
		closeGate := sync.OnceFunc(func() { close(release) })
		var mu sync.Mutex
		var handlerIDs []string
		var held *memorySubscription
		closeFixture := func() error { closeGate(); return lifecycleStop(bus) }
		driver := statetest.Driver{Close: closeFixture}
		if state != "stopped" {
			if err := bus.Start(context.Background()); err != nil {
				return driver, err
			}
		}
		if state == "draining" {
			sub, err := bus.Subscribe(context.Background(), "matrix.held", func(_ context.Context, e Event) error {
				mu.Lock()
				handlerIDs = append(handlerIDs, e.ID())
				mu.Unlock()
				<-release
				return nil
			})
			if err != nil {
				return driver, err
			}
			held = sub.(*memorySubscription)
			if err := bus.Publish(context.Background(), evt112("matrix.held")); err != nil {
				return driver, err
			}
			synctest.Wait()
			mu.Lock()
			entered := len(handlerIDs) == 1
			mu.Unlock()
			if !entered {
				return driver, errors.New("held handler did not enter")
			}
			if err := lifecycleStop(bus); !lifecyclePending(err) {
				return driver, fmt.Errorf("setup stop did not time out: %v", err)
			}
		}
		driver.Read = func() (statetest.Snapshot, error) {
			synctest.Wait()
			d, dropped := bus.Stats()
			e := lifecycleMatrixEvidence{ContextID: fmt.Sprintf("%p", bus.ctx), Delivered: d, Dropped: dropped, Topics: bus.Topics()}
			slices.Sort(e.Topics)
			for _, topic := range e.Topics {
				e.Subscribers += bus.SubscriberCount(topic)
			}
			bus.historyMutex.RLock()
			for _, events := range bus.eventHistory {
				for _, event := range events {
					e.HistoryIDs = append(e.HistoryIDs, event.ID())
				}
			}
			bus.historyMutex.RUnlock()
			slices.Sort(e.HistoryIDs)
			mu.Lock()
			e.HandlerIDs = slices.Clone(handlerIDs)
			mu.Unlock()
			e.Canceled = bus.ctx != nil && bus.ctx.Err() != nil
			if held != nil {
				select {
				case <-held.finished:
				default:
					e.Held = true
				}
			}
			actual := "stopped"
			if e.Canceled && e.Held {
				actual = "draining"
			} else if bus.isStarted.Load() && !e.Canceled {
				actual = "running"
			}
			data, err := json.Marshal(e)
			return statetest.Snapshot{State: actual, Evidence: string(data)}, err
		}
		driver.Apply = func(event string) error {
			ctx := context.Background()
			switch event {
			case "start":
				return bus.Start(ctx)
			case "stop":
				return lifecycleStop(bus)
			case "publish":
				return bus.Publish(ctx, evt112("matrix.other"))
			case "subscribe":
				_, err := bus.Subscribe(ctx, "matrix.other", func(context.Context, Event) error { return nil })
				return err
			case "subscribe-async":
				_, err := bus.SubscribeAsync(ctx, "matrix.other", func(context.Context, Event) error { return nil })
				return err
			default:
				return errors.New("unknown fixture operation")
			}
		}
		return driver, nil
	}}
}

func TestMemoryLifecycleContractStateMatrix(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := statetest.Spec{States: []string{"stopped", "running", "draining"}, Events: []string{"start", "publish", "subscribe", "subscribe-async", "stop"}}
		for _, state := range spec.States {
			for _, event := range spec.Events {
				cell := statetest.Cell{From: state, Event: event}
				switch {
				case state == "draining":
					cell.Outcome = statetest.Refuse
					if event == "start" || event == "stop" {
						cell.MatchError = lifecyclePending
					} else {
						cell.MatchError = lifecycleNotRunning
					}
				case state == "stopped" && event != "start" && event != "stop":
					cell.Outcome = statetest.Refuse
					cell.MatchError = lifecycleNotRunning
				default:
					cell.Outcome = statetest.Accept
					cell.To = state
					if event == "start" {
						cell.To = "running"
					}
					if event == "stop" {
						cell.To = "stopped"
					}
					cell.Check = func(before, after statetest.Snapshot) error {
						var b, a lifecycleMatrixEvidence
						if err := json.Unmarshal([]byte(before.Evidence), &b); err != nil {
							return err
						}
						if err := json.Unmarshal([]byte(after.Evidence), &a); err != nil {
							return err
						}
						if a.Delivered != b.Delivered || a.Dropped != b.Dropped || !slices.Equal(a.HandlerIDs, b.HandlerIDs) || a.Held != b.Held {
							return errors.New("unexpected delivery/handler effect")
						}
						switch event {
						case "publish":
							if len(a.HistoryIDs) != len(b.HistoryIDs)+1 || !slices.Equal(a.Topics, b.Topics) || a.Subscribers != b.Subscribers {
								return errors.New("healthy no-subscriber publish did not store exactly once")
							}
						case "subscribe", "subscribe-async":
							if a.Subscribers != b.Subscribers+1 || !slices.Equal(a.Topics, []string{"matrix.other"}) || !slices.Equal(a.HistoryIDs, b.HistoryIDs) {
								return errors.New("subscription effect mismatch")
							}
						case "start":
							if state == "running" && before.Evidence != after.Evidence {
								return errors.New("idempotent Start changed generation")
							}
							if a.Canceled || a.Subscribers != 0 || !slices.Equal(a.HistoryIDs, b.HistoryIDs) {
								return errors.New("new generation custody mismatch")
							}
						case "stop":
							if state == "stopped" && before.Evidence != after.Evidence {
								return errors.New("idempotent Stop changed generation")
							}
							if a.Subscribers != 0 || len(a.Topics) != 0 || !slices.Equal(a.HistoryIDs, b.HistoryIDs) {
								return errors.New("confirmed Stop custody mismatch")
							}
						}
						return nil
					}
				}
				spec.Cells = append(spec.Cells, cell)
			}
		}
		report, err := statetest.RunMatrix(spec, memoryLifecycleAdapter())
		require.NoError(t, err)
		require.Equal(t, 15, report.Executed)
		require.Zero(t, report.Excluded)
		require.Zero(t, report.Failed)
	})
}

// Settle a single held callback and one buffered copy, then exercise the
// blocked third sender through each of the three independent cancellation
// authorities. No select-arm ordering is assumed for already queued copies.
func TestMemoryLifecycleContractInterruptedPublish(t *testing.T) {
	for _, cause := range []string{"caller", "generation", "subscription"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bus := lifecycleMemoryBus("block")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				release := make(chan struct{})
				closeGate := sync.OnceFunc(func() { close(release) })
				defer func() { cancel(); closeGate(); require.NoError(t, lifecycleStop(bus)) }()
				require.NoError(t, bus.Start(context.Background()))
				var seen []string
				sub, err := bus.Subscribe(context.Background(), "interrupt", func(_ context.Context, e Event) error { seen = append(seen, e.ID()); <-release; return nil })
				require.NoError(t, err)
				first, second, third := evt112("interrupt"), evt112("interrupt"), evt112("interrupt")
				require.NoError(t, bus.Publish(ctx, first))
				synctest.Wait()
				require.Equal(t, []string{first.ID()}, seen)
				require.NoError(t, bus.Publish(ctx, second))
				synctest.Wait()
				result := make(chan error, 1)
				go func() { result <- bus.Publish(ctx, third) }()
				synctest.Wait()
				require.Empty(t, result, "third publish must be blocked")
				switch cause {
				case "caller":
					cancel()
				case "generation":
					require.ErrorIs(t, lifecycleStop(bus), ErrEventBusShutdownTimeout)
				case "subscription":
					require.NoError(t, sub.Cancel())
				}
				synctest.Wait()
				select {
				case err := <-result:
					if cause == "subscription" {
						require.Error(t, err, "retired subscription cannot report enqueue success")
					} else {
						require.True(t, lifecycleInterrupted(err), "canceled blocked publication reported success or wrong identity: %v", err)
					}
				default:
					t.Fatal("blocked publisher did not observe cancellation authority")
				}
				closeGate()
				require.NoError(t, lifecycleStop(bus))
				synctest.Wait()
				d, drop := bus.Stats()
				require.EqualValues(t, len(seen), d)
				require.EqualValues(t, 3, d+drop)
				require.NotContains(t, seen, third.ID())
			})
		})
	}
}

func TestMemoryLifecycleContractConcurrentStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("block")
		ctx := context.Background()
		release := make(chan struct{})
		closeGate := sync.OnceFunc(func() { close(release) })
		defer func() { closeGate(); require.NoError(t, lifecycleStop(bus)) }()
		require.NoError(t, bus.Start(ctx))
		var oldIDs []string
		old, err := bus.Subscribe(ctx, "restart", func(_ context.Context, e Event) error { oldIDs = append(oldIDs, e.ID()); <-release; return nil })
		require.NoError(t, err)
		first, queued := evt112("restart"), evt112("restart")
		require.NoError(t, bus.Publish(ctx, first))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, oldIDs)
		require.NoError(t, bus.Publish(ctx, queued))
		waiters := make(chan error, 2)
		for range 2 {
			go func() { waiters <- lifecycleStop(bus) }()
		}
		require.ErrorIs(t, <-waiters, ErrEventBusShutdownTimeout)
		require.ErrorIs(t, <-waiters, ErrEventBusShutdownTimeout)
		synctest.Wait()
		require.ErrorIs(t, bus.Start(ctx), ErrEventBusShutdownTimeout)
		require.ErrorIs(t, bus.Publish(ctx, evt112("other")), ErrEventBusNotStarted)
		closeGate()
		for range 2 {
			go func() { waiters <- lifecycleStop(bus) }()
		}
		require.NoError(t, <-waiters)
		require.NoError(t, <-waiters)
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, oldIDs, "queued copy cannot start after generation closes")
		d, drop := bus.Stats()
		require.EqualValues(t, 1, d)
		require.EqualValues(t, 1, drop)
		require.Empty(t, bus.Topics())
		require.Zero(t, bus.SubscriberCount("restart"))
		require.Empty(t, old.(*memorySubscription).eventCh)
		select {
		case <-old.(*memorySubscription).finished:
		default:
			t.Fatal("old listener not quiesced")
		}

	})
}

func TestMemoryLifecycleContractRestartRetiresHandles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("block")
		ctx := context.Background()
		defer func() { require.NoError(t, lifecycleStop(bus)) }()
		require.NoError(t, bus.Start(ctx))
		oldTimer := bus.retentionTimer
		var oldIDs []string
		old, err := bus.Subscribe(ctx, "restart", func(_ context.Context, e Event) error { oldIDs = append(oldIDs, e.ID()); return nil })
		require.NoError(t, err)
		first := evt112("restart")
		require.NoError(t, bus.Publish(ctx, first))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, oldIDs)
		require.NoError(t, lifecycleStop(bus))
		synctest.Wait()
		require.Empty(t, bus.Topics())
		require.Zero(t, bus.SubscriberCount("restart"))
		select {
		case <-old.(*memorySubscription).finished:
		default:
			t.Fatal("old listener still active")
		}
		require.NoError(t, bus.Start(ctx))
		require.NotSame(t, oldTimer, bus.retentionTimer)
		require.False(t, oldTimer.Stop(), "old retention timer must no longer be armed")
		var freshIDs []string
		fresh, err := bus.Subscribe(ctx, "restart", func(_ context.Context, e Event) error { freshIDs = append(freshIDs, e.ID()); return nil })
		require.NoError(t, err)
		require.NotEqual(t, old.ID(), fresh.ID())
		require.NoError(t, old.Cancel())
		_ = bus.Unsubscribe(ctx, old) // stale handle is idempotent or explicitly rejected, never current authority
		require.Equal(t, 1, bus.SubscriberCount("restart"))
		next := evt112("restart")
		require.NoError(t, bus.Publish(ctx, next))
		synctest.Wait()
		require.NoError(t, lifecycleStop(bus))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, oldIDs)
		require.Equal(t, []string{next.ID()}, freshIDs)
		d, drop := bus.Stats()
		require.EqualValues(t, 2, d)
		require.Zero(t, drop)
		require.Empty(t, bus.Topics())
	})
}

func TestMemoryLifecycleContractParentCanceledAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("block")
		ctx, cancel := context.WithCancel(context.Background())
		release := make(chan struct{})
		closeGate := sync.OnceFunc(func() { close(release) })
		defer func() { cancel(); closeGate(); require.NoError(t, lifecycleStop(bus)) }()
		require.NoError(t, bus.Start(ctx))
		entered := make(chan struct{})
		_, err := bus.Subscribe(context.Background(), "held", func(context.Context, Event) error { close(entered); <-release; return nil })
		require.NoError(t, err)
		require.NoError(t, bus.Publish(context.Background(), evt112("held")))
		<-entered
		cancel()
		synctest.Wait()
		require.Error(t, bus.Start(context.Background()), "canceled generation with active callback cannot claim new readiness")
		require.ErrorIs(t, bus.Publish(context.Background(), evt112("other")), ErrEventBusNotStarted)
		_, err = bus.Subscribe(context.Background(), "other", func(context.Context, Event) error { return nil })
		require.ErrorIs(t, err, ErrEventBusNotStarted)
		_, err = bus.SubscribeAsync(context.Background(), "other", func(context.Context, Event) error { return nil })
		require.ErrorIs(t, err, ErrEventBusNotStarted)
		bus.historyMutex.RLock()
		history := len(bus.eventHistory["other"])
		bus.historyMutex.RUnlock()
		require.Zero(t, history)
		require.NotContains(t, bus.Topics(), "other")
	})
}

func TestMemoryLifecycleContractForeignSubscriptionRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := lifecycleMemoryBus("block"), lifecycleMemoryBus("block")
		ctx := context.Background()
		require.NoError(t, a.Start(ctx))
		require.NoError(t, b.Start(ctx))
		defer func() { require.NoError(t, lifecycleStop(a)); require.NoError(t, lifecycleStop(b)) }()
		var received []string
		sub, err := b.Subscribe(ctx, "foreign", func(_ context.Context, e Event) error { received = append(received, e.ID()); return nil })
		require.NoError(t, err)
		require.ErrorIs(t, a.Unsubscribe(ctx, sub), ErrInvalidSubscriptionType, "foreign handle must not be canceled by another bus")
		e := evt112("foreign")
		require.NoError(t, b.Publish(ctx, e))
		synctest.Wait()
		require.Equal(t, []string{e.ID()}, received)
		require.Equal(t, 1, b.SubscriberCount("foreign"))
	})
}

func TestMemoryLifecycleContractConfiguredLoss(t *testing.T) {
	for _, mode := range []string{"drop", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bus := lifecycleMemoryBus(mode)
				ctx := context.Background()
				release := make(chan struct{})
				closeGate := sync.OnceFunc(func() { close(release) })
				defer func() { closeGate(); require.NoError(t, lifecycleStop(bus)) }()
				require.NoError(t, bus.Start(ctx))
				_, err := bus.Subscribe(ctx, "full", func(context.Context, Event) error { <-release; return nil })
				require.NoError(t, err)
				require.NoError(t, bus.Publish(ctx, evt112("full")))
				synctest.Wait()
				require.NoError(t, bus.Publish(ctx, evt112("full")))
				require.NoError(t, bus.Publish(ctx, evt112("full")), "configured queue-full loss remains best effort")
				d, drop := bus.Stats()
				require.Zero(t, d)
				require.EqualValues(t, 1, drop)
				closeGate()
				require.NoError(t, lifecycleStop(bus))
				synctest.Wait()
				d, drop = bus.Stats()
				require.EqualValues(t, 3, d+drop)
			})
		})
	}
}

// A separate deterministic control preserves healthy no-subscriber success;
// cancellation before admission must not store a history event or count loss.
func TestMemoryLifecycleContractPreCanceledCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("drop")
		ctx := context.Background()
		require.NoError(t, bus.Start(ctx))
		defer func() { require.NoError(t, lifecycleStop(bus)) }()
		require.NoError(t, bus.Publish(ctx, evt112("healthy")))
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		require.ErrorIs(t, bus.Publish(canceled, evt112("no-matches")), context.Canceled)
		bus.historyMutex.RLock()
		n := len(bus.eventHistory["no-matches"])
		healthy := len(bus.eventHistory["healthy"])
		bus.historyMutex.RUnlock()
		require.Zero(t, n)
		require.Equal(t, 1, healthy)
		d, drop := bus.Stats()
		require.Zero(t, d)
		require.Zero(t, drop)
	})
}

// Two eligible copies: the map iteration can reach the fast subscriber before
// or after the held one. Neither legitimate order can turn a canceled partial
// fanout into overall success; all six copies must be observable at quiescence.
func TestMemoryLifecycleContractPartialFanoutCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("block")
		ctx := context.Background()
		pubCtx, cancel := context.WithCancel(ctx)
		release := make(chan struct{})
		closeGate := sync.OnceFunc(func() { close(release) })
		defer func() { cancel(); closeGate(); require.NoError(t, lifecycleStop(bus)) }()
		require.NoError(t, bus.Start(ctx))
		var slowIDs, fastIDs []string
		_, err := bus.Subscribe(ctx, "fanout", func(_ context.Context, e Event) error { slowIDs = append(slowIDs, e.ID()); <-release; return nil })
		require.NoError(t, err)
		_, err = bus.Subscribe(ctx, "fanout", func(_ context.Context, e Event) error { fastIDs = append(fastIDs, e.ID()); return nil })
		require.NoError(t, err)
		first, second, third := evt112("fanout"), evt112("fanout"), evt112("fanout")
		require.NoError(t, bus.Publish(ctx, first))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, slowIDs)
		require.Equal(t, []string{first.ID()}, fastIDs)
		require.NoError(t, bus.Publish(ctx, second))
		synctest.Wait()
		require.Equal(t, []string{first.ID(), second.ID()}, fastIDs)
		result := make(chan error, 1)
		go func() { result <- bus.Publish(pubCtx, third) }()
		synctest.Wait()
		require.Empty(t, result)
		cancel()
		synctest.Wait()
		select {
		case err := <-result:
			require.ErrorIs(t, err, context.Canceled, "whole publication cannot certify a canceled recipient")
		default:
			t.Fatal("canceled partial fanout remained blocked")
		}
		closeGate()
		require.NoError(t, lifecycleStop(bus))
		synctest.Wait()
		require.NotContains(t, slowIDs, third.ID())
		require.Contains(t, [][]string{{first.ID(), second.ID()}, {first.ID(), second.ID(), third.ID()}}, fastIDs)
		d, drop := bus.Stats()
		require.EqualValues(t, len(slowIDs)+len(fastIDs), d)
		require.EqualValues(t, 6, d+drop)
	})
}

func TestMemoryLifecycleContractAsyncQueuedCopyNotRestarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := lifecycleMemoryBus("block")
		ctx := context.Background()
		release := make(chan struct{})
		closeGate := sync.OnceFunc(func() { close(release) })
		defer func() { closeGate(); require.NoError(t, lifecycleStop(bus)) }()
		require.NoError(t, bus.Start(ctx))
		var received []string
		_, err := bus.SubscribeAsync(ctx, "async", func(_ context.Context, e Event) error { received = append(received, e.ID()); <-release; return nil })
		require.NoError(t, err)
		first, second := evt112("async"), evt112("async")
		require.NoError(t, bus.Publish(ctx, first))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, received)
		require.NoError(t, bus.Publish(ctx, second))
		synctest.Wait()
		require.Len(t, bus.workerPool, 1)
		require.ErrorIs(t, lifecycleStop(bus), ErrEventBusShutdownTimeout)
		closeGate()
		require.NoError(t, lifecycleStop(bus))
		synctest.Wait()
		require.Equal(t, []string{first.ID()}, received, "queued async copy cannot start after retirement")
		d, drop := bus.Stats()
		require.EqualValues(t, 1, d)
		require.EqualValues(t, 1, drop)
		require.Empty(t, bus.workerPool)
		require.Empty(t, bus.Topics())
	})
}
