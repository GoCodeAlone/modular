package eventbus

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GoCodeAlone/modular"
	ceevent "github.com/cloudevents/sdk-go/v2/event"
	"github.com/stretchr/testify/require"
)

// CloudEvents Event.Type/Time delegate to the caller-owned EventContext.
// Embedding the actual context preserves the remaining SDK behavior while
// exercising panicking/reentrant reads without any fake bus lifecycle.
type lifecycleCallerEventContext struct {
	ceevent.EventContext
	getType func() string
	getTime func() time.Time
	setTime func(time.Time) error
}

func (c *lifecycleCallerEventContext) GetType() string {
	if c.getType != nil {
		return c.getType()
	}
	return c.EventContext.GetType()
}
func (c *lifecycleCallerEventContext) GetTime() time.Time {
	if c.getTime != nil {
		return c.getTime()
	}
	return c.EventContext.GetTime()
}

func (c *lifecycleCallerEventContext) SetTime(when time.Time) error {
	if c.setTime != nil {
		return c.setTime(when)
	}
	return c.EventContext.SetTime(when)
}

// Watchdog only: a regression may strand its own mutex before Stop can read
// its deadline. The isolated bus is never reused after an unknown wait.
func lifecycleAwaitStop(t *testing.T, bus *MemoryEventBus) {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- lifecycleStop(bus) }()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Stop was blocked behind caller-owned code")
	}
}

func TestMemoryLifecycleContractCallerTypePanicDoesNotPoisonGeneration(t *testing.T) {
	bus := lifecycleMemoryBus("block")
	ctx := context.Background()
	e := evt112("panic")
	e.Context = &lifecycleCallerEventContext{EventContext: e.Context, getType: func() string { panic("synthetic event type panic") }}
	// A denied operation does not invoke caller-owned preflight.
	require.ErrorIs(t, bus.Publish(ctx, e), ErrEventBusNotStarted)
	require.NoError(t, bus.Start(ctx))
	_, err := bus.Subscribe(ctx, "panic", func(context.Context, Event) error { return nil })
	require.NoError(t, err)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, bus.Publish(canceled, e), context.Canceled)
	require.PanicsWithValue(t, "synthetic event type panic", func() { _ = bus.Publish(ctx, e) })
	lifecycleAwaitStop(t, bus)
	require.NoError(t, bus.Start(ctx))
	// Cache one exact Type even for a nonmatching publication. Topics is a safe
	// reentrant observation; history must not consult type again under lock.
	calls := 0
	healthy := evt112("healthy")
	healthy.Context = &lifecycleCallerEventContext{EventContext: healthy.Context, getType: func() string { calls++; require.Empty(t, bus.Topics()); return "healthy" }}
	require.NoError(t, bus.Publish(ctx, healthy))
	require.Equal(t, 1, calls)
	lifecycleAwaitStop(t, bus)
	bus.historyMutex.RLock()
	panicN, healthyN := len(bus.eventHistory["panic"]), len(bus.eventHistory["healthy"])
	bus.historyMutex.RUnlock()
	require.Zero(t, panicN)
	require.Equal(t, 1, healthyN)
	d, drop := bus.Stats()
	require.Zero(t, d)
	require.Zero(t, drop)
}

func TestMemoryLifecycleContractCallerTypeReentryRefusesStaleGeneration(t *testing.T) {
	bus := lifecycleMemoryBus("block")
	ctx := context.Background()
	require.NoError(t, bus.Start(ctx))
	old, err := bus.Subscribe(ctx, "reentrant", func(context.Context, Event) error { return errors.New("stale publication must not run") })
	require.NoError(t, err)
	calls := 0
	var callbackErr error
	e := evt112("reentrant")
	e.Context = &lifecycleCallerEventContext{EventContext: e.Context, getType: func() string {
		calls++
		if len(bus.Topics()) != 1 {
			callbackErr = errors.New("wrong original registry")
			return "reentrant"
		}
		if callbackErr = lifecycleStop(bus); callbackErr != nil {
			return "reentrant"
		}
		callbackErr = bus.Start(ctx)
		return "reentrant"
	}}
	result := make(chan error, 1)
	go func() { result <- bus.Publish(ctx, e) }()
	select {
	case err = <-result:
		require.ErrorIs(t, err, ErrEventBusNotStarted)
	case <-time.After(3 * time.Second):
		t.Fatal("caller Type reentry blocked in lifecycle admission")
	}
	require.NoError(t, callbackErr)
	require.Equal(t, 1, calls)
	require.Empty(t, bus.Topics())
	select {
	case <-old.(*memorySubscription).finished:
	default:
		t.Fatal("previous generation listener not quiesced")
	}
	bus.historyMutex.RLock()
	n := len(bus.eventHistory["reentrant"])
	bus.historyMutex.RUnlock()
	require.Zero(t, n)
	d, drop := bus.Stats()
	require.Zero(t, d)
	require.Zero(t, drop)
	lifecycleAwaitStop(t, bus)
}

func TestMemoryLifecycleContractRetentionUsesOwnedTimestamp(t *testing.T) {
	bus := lifecycleMemoryBus("drop")
	ctx := context.Background()
	require.NoError(t, bus.Start(ctx))
	defer lifecycleAwaitStop(t, bus)
	calls := 0
	e := evt112("history")
	past := time.Now().AddDate(-1, 0, 0)
	e.Context = &lifecycleCallerEventContext{EventContext: e.Context, getTime: func() time.Time {
		calls++
		if calls > 1 {
			panic("retention reentered caller time")
		}
		return past
	}}
	require.NoError(t, bus.Publish(ctx, e))
	require.Equal(t, 1, calls)
	require.NotPanics(t, bus.cleanupOldEvents)
	require.Equal(t, 1, calls)
	bus.historyMutex.RLock()
	n := len(bus.eventHistory["history"])
	bus.historyMutex.RUnlock()
	require.Zero(t, n)
}

func TestMemoryLifecycleContractExplicitCancelUnsubscribeTopicDeletedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		bus := lifecycleMemoryBus("block")
		defer func() { require.NoError(t, lifecycleStop(bus)) }()
		app := modular.NewObservableApplication(modular.NewStdConfigProvider(struct{}{}), &testLogger{})
		observer := newTestEventObserver()
		require.NoError(t, app.RegisterObserver(observer))
		module := NewModule().(*EventBusModule)
		require.NoError(t, module.RegisterObservers(app))
		bus.SetModule(module)
		deleted := func() int {
			n := 0
			for _, e := range observer.GetEvents() {
				if e.Type() == EventTypeTopicDeleted {
					n++
				}
			}
			return n
		}
		require.NoError(t, bus.Start(ctx))
		sub, err := bus.Subscribe(ctx, "retire", func(context.Context, Event) error { return nil })
		require.NoError(t, err)
		synctest.Wait()
		require.NoError(t, sub.Cancel())
		synctest.Wait()
		require.Empty(t, bus.Topics())
		require.Equal(t, 1, deleted())
		require.NoError(t, bus.Unsubscribe(ctx, sub))
		require.NoError(t, sub.Cancel())
		synctest.Wait()
		require.Equal(t, 1, deleted(), "same explicit deletion must not be emitted twice")
		fresh, err := bus.Subscribe(ctx, "retire", func(context.Context, Event) error { return nil })
		require.NoError(t, err)
		require.NoError(t, bus.Unsubscribe(ctx, fresh))
		synctest.Wait()
		require.Equal(t, 2, deleted(), "ordinary explicit unsubscribe still emits deletion")
		_, err = bus.Subscribe(ctx, "natural-stop", func(context.Context, Event) error { return nil })
		require.NoError(t, err)
		require.NoError(t, lifecycleStop(bus))
		synctest.Wait()
		require.Equal(t, 2, deleted(), "natural generation teardown is not a new explicit unsubscribe event")
	})
}

// The exact actual SDK writer is reached only when the first Time returns zero.
func lifecycleTimeEvent(method string, invoke func()) Event {
	e := evt112("preflight")
	c := &lifecycleCallerEventContext{EventContext: e.Context}
	switch method {
	case "Time":
		c.getTime = func() time.Time {
			invoke()
			return time.Time{}
		}
	case "SetTime":
		c.getTime = func() time.Time { return time.Time{} }
		c.setTime = func(when time.Time) error {
			invoke()
			return c.EventContext.SetTime(when)
		}
	}
	e.Context = c
	return e
}

// Override genuine context methods, never the bus or its generation. The
// callback is one-shot: subsequent methods return a normal live context.
type lifecycleCallerContext struct {
	context.Context
	onErr  func()
	onDone func()
}

func (c *lifecycleCallerContext) Err() error {
	if f := c.onErr; f != nil {
		c.onErr = nil
		f()
	}
	return c.Context.Err()
}

func (c *lifecycleCallerContext) Done() <-chan struct{} {
	if f := c.onDone; f != nil {
		c.onDone = nil
		f()
	}
	return c.Context.Done()
}

type lifecycleCallerResult struct {
	err        error
	panicValue any
}

// Recover inside the operation goroutine so a test failure can report the
// original panic and a blocked admission cannot strand the test main goroutine.
func lifecycleCallerOperation(t *testing.T, op func() error) lifecycleCallerResult {
	t.Helper()
	done := make(chan lifecycleCallerResult, 1)
	go func() {
		var result lifecycleCallerResult
		defer func() {
			result.panicValue = recover()
			done <- result
		}()
		result.err = op()
	}()
	select {
	case result := <-done:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("caller preflight operation did not return")
		return lifecycleCallerResult{}
	}
}

func TestMemoryLifecycleContractCallerTimeAndSetTimeCustody(t *testing.T) {
	for _, method := range []string{"Time", "SetTime"} {
		for _, reenter := range []bool{false, true} {
			name := method + "/panic"
			if reenter {
				name = method + "/restart"
			}
			t.Run(name, func(t *testing.T) {
				bus := lifecycleMemoryBus("block")
				ctx := context.Background()
				require.NoError(t, bus.Start(ctx))
				calls := 0
				var callbackErr error
				e := lifecycleTimeEvent(method, func() {
					calls++
					if !reenter {
						panic("synthetic event time preflight")
					}
					if callbackErr = lifecycleStop(bus); callbackErr == nil {
						callbackErr = bus.Start(ctx)
					}
				})
				// Time may be read again after SetTime; callback is one-shot
				// for this case to isolate the original preflight boundary.
				if method == "Time" {
					c := e.Context.(*lifecycleCallerEventContext)
					get := c.getTime
					c.getTime = func() time.Time {
						c.getTime = nil
						get()
						return time.Now()
					}
				}
				result := lifecycleCallerOperation(t, func() error { return bus.Publish(ctx, e) })
				require.Equal(t, 1, calls)
				require.NoError(t, callbackErr)
				if reenter {
					require.Nil(t, result.panicValue)
					require.ErrorIs(t, result.err, ErrEventBusNotStarted)
				} else {
					require.Equal(t, "synthetic event time preflight", result.panicValue)
				}
				lifecycleAwaitStop(t, bus)
				bus.historyMutex.RLock()
				n := len(bus.eventHistory["preflight"])
				bus.historyMutex.RUnlock()
				require.Zero(t, n)
				d, drop := bus.Stats()
				require.Zero(t, d)
				require.Zero(t, drop)
				require.NoError(t, bus.Start(ctx))
				require.NoError(t, bus.Publish(ctx, evt112("healthy")))
				lifecycleAwaitStop(t, bus)
			})
		}
	}
}

func TestMemoryLifecycleContractCallerContextPreflightCustody(t *testing.T) {
	for _, method := range []string{"Err", "Done"} {
		for _, operation := range []string{"publish", "subscribe", "subscribe-async"} {
			for _, reenter := range []bool{false, true} {
				name := operation + "/" + method + "/panic"
				if reenter {
					name = operation + "/" + method + "/restart"
				}
				t.Run(name, func(t *testing.T) {
					bus := lifecycleMemoryBus("block")
					parent := context.Background()
					require.NoError(t, bus.Start(parent))
					calls := 0
					var callbackErr error
					invoke := func() {
						calls++
						if !reenter {
							panic("synthetic caller context preflight")
						}
						if callbackErr = lifecycleStop(bus); callbackErr == nil {
							callbackErr = bus.Start(parent)
						}
					}
					ctx := &lifecycleCallerContext{Context: parent}
					if method == "Err" {
						ctx.onErr = invoke
					} else {
						ctx.onDone = invoke
					}
					result := lifecycleCallerOperation(t, func() error {
						switch operation {
						case "publish":
							return bus.Publish(ctx, evt112("preflight"))
						case "subscribe":
							_, err := bus.Subscribe(ctx, "preflight", func(context.Context, Event) error { return nil })
							return err
						default:
							_, err := bus.SubscribeAsync(ctx, "preflight", func(context.Context, Event) error { return nil })
							return err
						}
					})
					require.Equal(t, 1, calls)
					require.NoError(t, callbackErr)
					if reenter {
						require.Nil(t, result.panicValue)
						require.ErrorIs(t, result.err, ErrEventBusNotStarted)
					} else {
						require.Equal(t, "synthetic caller context preflight", result.panicValue)
					}
					require.Empty(t, bus.Topics())
					lifecycleAwaitStop(t, bus)
					bus.historyMutex.RLock()
					n := len(bus.eventHistory["preflight"])
					bus.historyMutex.RUnlock()
					require.Zero(t, n)
					d, drop := bus.Stats()
					require.Zero(t, d)
					require.Zero(t, drop)
					require.NoError(t, bus.Start(parent))
					lifecycleAwaitStop(t, bus)
				})
			}
		}
	}
}

func TestMemoryLifecycleContractCallerStartContextPanic(t *testing.T) {
	for _, method := range []string{"Err", "Done"} {
		t.Run(method, func(t *testing.T) {
			bus := lifecycleMemoryBus("block")
			parent := context.Background()
			ctx := &lifecycleCallerContext{Context: parent}
			invoke := func() { panic("synthetic start context preflight") }
			if method == "Err" {
				ctx.onErr = invoke
			} else {
				ctx.onDone = invoke
			}
			result := lifecycleCallerOperation(t, func() error { return bus.Start(ctx) })
			require.Equal(t, "synthetic start context preflight", result.panicValue)
			lifecycleAwaitStop(t, bus)
			require.NoError(t, bus.Start(parent))
			require.NoError(t, bus.Publish(parent, evt112("healthy")))
			lifecycleAwaitStop(t, bus)
		})
	}
}
