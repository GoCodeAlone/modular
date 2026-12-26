package eventbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/google/uuid"
)

// MemoryEventBus implements EventBus using in-memory channels
type MemoryEventBus struct {
	config         *EventBusConfig
	subscriptions  map[string]map[string]*memorySubscription
	topicMutex     sync.RWMutex
	lifecycleMu    sync.Mutex // generation admission and one shutdown flight
	draining       bool
	generation     uint64
	stopDone       chan struct{}
	workerPool     chan func()
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	isStarted      atomic.Bool
	eventHistory   map[string][]memoryHistoryEntry
	historyMutex   sync.RWMutex
	retentionTimer *time.Timer
	module         *EventBusModule // Reference to emit events
	pubCounter     uint64          // for rotation fairness
	deliveredCount uint64          // stats
	droppedCount   uint64          // stats
}

// The history owns the timestamp observed before generation admission. Retention
// never invokes caller-provided EventContext methods under its history lock.
type memoryHistoryEntry struct {
	Event
	when time.Time
}

// memorySubscription represents a subscription in the memory event bus
type memorySubscription struct {
	id         string
	topic      string
	handler    EventHandler
	isAsync    bool
	eventCh    chan Event
	done       chan struct{}
	finished   chan struct{} // closed when handler goroutine exits
	cancelled  bool
	mutex      sync.RWMutex
	owner      *MemoryEventBus
	generation uint64
	senders    sync.WaitGroup // Add only while registration is active under mutex
}

// Topic returns the topic of the subscription
func (s *memorySubscription) Topic() string {
	return s.topic
}

// ID returns the unique identifier for the subscription
func (s *memorySubscription) ID() string {
	return s.id
}

// IsAsync returns whether the subscription is asynchronous
func (s *memorySubscription) IsAsync() bool {
	return s.isAsync
}

// isCancelled is a helper for internal fast path checks without exposing lock details
func (s *memorySubscription) isCancelled() bool {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return s.cancelled
}

// reserveSender pins one eligible publication copy. Retirement closes this
// admission before the listener waits for all previously admitted senders.
func (s *memorySubscription) reserveSender() bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.cancelled {
		return false
	}
	s.senders.Add(1)
	return true
}

// retire closes sender admission and removes only this exact registration.
// When owned, the topic and subscription locks use the same order as Publish.
func (s *memorySubscription) retire() bool {
	if s.owner != nil {
		return s.owner.removeSubscription(s)
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.cancelLocked()
	return false
}

func (s *memorySubscription) cancelLocked() {
	if !s.cancelled {
		s.cancelled = true
		close(s.done)
	}
}

// Cancel retires registration, not callbacks already admitted to execution.
// Emit deletion on explicit last-topic retirement; a later Unsubscribe of
// the same handle observes no second deletion.
func (s *memorySubscription) Cancel() error {
	if s.retire() {
		s.owner.emitEvent(context.Background(), EventTypeTopicDeleted, "memory-eventbus", map[string]interface{}{"topic": s.topic})
	}
	return nil
}

// NewMemoryEventBus creates a new in-memory event bus
func NewMemoryEventBus(config *EventBusConfig) *MemoryEventBus {
	return &MemoryEventBus{
		config:        config,
		subscriptions: make(map[string]map[string]*memorySubscription),
		eventHistory:  make(map[string][]memoryHistoryEntry),
		module:        nil, // Will be set when attached to a module
	}
}

// SetModule sets the parent module for event emission
func (m *MemoryEventBus) SetModule(module *EventBusModule) {
	m.module = module
}

// emitEvent emits an event through the module if available
func (m *MemoryEventBus) emitEvent(ctx context.Context, eventType, source string, data map[string]interface{}) {
	if m.module != nil {
		event := modular.NewCloudEvent(eventType, source, data, nil)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("observer panic in eventbus emit", "error", r)
				}
			}()
			if err := m.module.EmitEvent(ctx, event); err != nil {
				// Log but don't fail the operation
				slog.Debug("Failed to emit event", "type", eventType, "error", err)
			}
		}()
	}
}

// runningLocked is the sole admission predicate. A canceled parent context
// closes admission even before explicit Stop begins reconciliation.
func (m *MemoryEventBus) runningLocked() bool {
	return m.isStarted.Load() && !m.draining && m.ctx.Err() == nil
}

// Start initializes a fresh generation only after confirmed previous cleanup.
func (m *MemoryEventBus) Start(ctx context.Context) error {
	return m.startGeneration(ctx, m.cleanupOldEvents)
}

// Bind the generation's retention operation once, alongside its context and
// timer. Keeping it explicit permits deterministic ownership qualification.
func (m *MemoryEventBus) startGeneration(ctx context.Context, cleanupRetention func()) error {
	m.lifecycleMu.Lock()
	if m.isStarted.Load() {
		running := m.runningLocked()
		m.lifecycleMu.Unlock()
		if !running {
			return ErrEventBusShutdownTimeout
		}
		return nil
	}
	before := m.generation
	m.lifecycleMu.Unlock()
	// Creating a child can call caller-owned context methods; never do that
	// under the lifecycle lock. Revalidate generation before installing it.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w", err)
	}
	genCtx, cancel := context.WithCancel(ctx) //nolint:gosec // G118: retained generation cancel is stored on admission and called by Stop
	m.lifecycleMu.Lock()
	if m.isStarted.Load() {
		running := m.runningLocked()
		m.lifecycleMu.Unlock()
		cancel()
		if !running {
			return ErrEventBusShutdownTimeout
		}
		return nil
	}
	if m.generation != before {
		m.lifecycleMu.Unlock()
		cancel()
		return ErrEventBusNotStarted
	}
	if err := genCtx.Err(); err != nil {
		m.lifecycleMu.Unlock()
		cancel()
		return fmt.Errorf("%w", err)
	}
	defer m.lifecycleMu.Unlock()
	m.ctx, m.cancel = genCtx, cancel
	m.generation++
	m.stopDone = nil
	m.workerPool = make(chan func(), m.config.MaxEventQueueSize)
	for range m.config.WorkerCount {
		m.wg.Add(1)
		go m.worker()
	}
	// The timer loop is a generation-owned worker, joined before restart.
	m.retentionTimer = time.NewTimer(24 * time.Hour)
	m.wg.Add(1)
	go m.retentionLoop(genCtx, m.retentionTimer, cleanupRetention)
	m.isStarted.Store(true)
	return nil
}

// Stop closes admission once and joins the same owned completion on every
// call. An expired caller deadline never permits a competing generation.
func (m *MemoryEventBus) Stop(ctx context.Context) error {
	m.lifecycleMu.Lock()
	if !m.isStarted.Load() {
		m.lifecycleMu.Unlock()
		return nil
	}
	if !m.draining {
		m.draining = true
		m.stopDone = make(chan struct{})
		go m.finishStop(m.stopDone, m.cancel)
	}
	done := m.stopDone
	m.lifecycleMu.Unlock()
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		// A known completed generation can be reported even if the caller
		// deadline became ready at the same instant.
		select {
		case <-done:
			return nil
		default:
			return ErrEventBusShutdownTimeout
		}
	}
}

func (m *MemoryEventBus) finishStop(done chan struct{}, cancel context.CancelFunc) {
	// Cancellation can consult a caller-owned parent context; run it in the
	// retained flight, outside the lifecycle lock and individual Stop deadlines.
	cancel()
	// No Add can race Wait: running admission was closed under lifecycleMu.
	// All admitted publishers, listeners, workers and the timer are joined.
	m.wg.Wait()
	m.drainWorkerPool()
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.topicMutex.Lock()
	m.subscriptions = make(map[string]map[string]*memorySubscription)
	m.topicMutex.Unlock()
	m.isStarted.Store(false)
	m.draining = false
	close(done)
}

// drainWorkerPool counts any async handler tasks still queued in the worker
// pool as dropped. It MUST be called only after m.wg.Wait() has completed (no
// concurrent senders from handleEvents, no concurrent receivers in worker), so
// the non-blocking drain is race-free.
func (m *MemoryEventBus) drainWorkerPool() {
	for {
		select {
		case <-m.workerPool:
			atomic.AddUint64(&m.droppedCount, 1)
		default:
			return
		}
	}
}

// matchesTopic checks if an event topic matches a subscription topic pattern
// Supports wildcard patterns like "user.*" matching "user.created", "user.updated", etc.
func matchesTopic(eventTopic, subscriptionTopic string) bool {
	// Exact match
	if eventTopic == subscriptionTopic {
		return true
	}

	// Wildcard match - check if subscription topic ends with *
	if len(subscriptionTopic) > 1 && subscriptionTopic[len(subscriptionTopic)-1] == '*' {
		prefix := subscriptionTopic[:len(subscriptionTopic)-1]
		return len(eventTopic) >= len(prefix) && eventTopic[:len(prefix)] == prefix
	}

	return false
}

// runningGeneration is an observation, not admission. The caller must recheck
// the same generation after its own code runs.
func (m *MemoryEventBus) runningGeneration() (uint64, error) {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	if !m.runningLocked() {
		return 0, ErrEventBusNotStarted
	}
	return m.generation, nil
}

func canceledCaller(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w", err)
	}
	return context.Canceled // defensively fail closed for a closed Done channel
}

// Publish admits a snapshot of eligible copies as one owned generation
// operation. Cancellation may interrupt partial fanout; it is never a
// success receipt or permission to retry copies already accepted.
func (m *MemoryEventBus) Publish(ctx context.Context, event Event) error {
	generation, err := m.runningGeneration()
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return fmt.Errorf("%w", err)
	}
	callerDone := ctx.Done()
	// EventContext is caller-owned. Type/Time/SetTime may panic or reenter us.
	// Capture them before reserving ownership, then recheck the exact observed
	// generation and caller cancellation. No caller code under either lock.
	publishedTopic := event.Type()
	when := event.Time()
	if when.IsZero() {
		event.SetTime(time.Now())
		when = event.Time()
	}
	m.lifecycleMu.Lock()
	if !m.runningLocked() || m.generation != generation {
		m.lifecycleMu.Unlock()
		return ErrEventBusNotStarted
	}
	select {
	case <-callerDone:
		m.lifecycleMu.Unlock()
		return canceledCaller(ctx)
	default:
	}
	genCtx := m.ctx
	m.wg.Add(1)
	defer m.wg.Done()
	// Snapshot exact eligible recipient identities before releasing admission.
	m.topicMutex.RLock()
	var allMatchingSubs []*memorySubscription
	for topic, subs := range m.subscriptions {
		if matchesTopic(publishedTopic, topic) {
			for _, sub := range subs {
				if !sub.isCancelled() {
					allMatchingSubs = append(allMatchingSubs, sub)
				}
			}
		}
	}
	m.topicMutex.RUnlock()
	m.lifecycleMu.Unlock()
	// Account for every eligible copy even if cancellation cuts short fanout.
	next := 0
	defer func() {
		for range allMatchingSubs[next:] {
			atomic.AddUint64(&m.droppedCount, 1)
		}
	}()
	m.storeEventHistory(publishedTopic, when, event)
	// Preserve the existing optional rotating fanout order.
	if m.config.RotateSubscriberOrder && len(allMatchingSubs) > 1 {
		count := atomic.AddUint64(&m.pubCounter, 1) - 1
		offset := count % uint64(len(allMatchingSubs))
		if offset != 0 {
			rotated := make([]*memorySubscription, 0, len(allMatchingSubs))
			for i := offset; i < uint64(len(allMatchingSubs)); i++ {
				rotated = append(rotated, allMatchingSubs[i])
			}
			for i := uint64(0); i < offset; i++ {
				rotated = append(rotated, allMatchingSubs[i])
			}
			allMatchingSubs = rotated
		}
	}
	for _, sub := range allMatchingSubs {
		// Pin only the copy about to be sent; a blocked earlier recipient must
		// not keep an unrelated retired subscriber's listener in custody.
		sent, err := m.sendReserved(ctx, genCtx, sub, event)
		if !sent {
			atomic.AddUint64(&m.droppedCount, 1)
		}
		next++
		if err != nil {
			return err
		}
		if !sent {
			slog.Warn("Subscriber channel full, dropping event", "topic", publishedTopic, "subscription_id", sub.id, "delivery_mode", m.config.DeliveryMode)
		}
	}
	// Zero recipients remains healthy success only while both contexts are live.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := genCtx.Err(); err != nil {
		return errors.Join(ErrEventBusNotStarted, err)
	}
	return nil
}

func publicationCanceled(ctx, genCtx context.Context, sub *memorySubscription) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := genCtx.Err(); err != nil {
		return errors.Join(ErrEventBusNotStarted, err)
	}
	if sub.isCancelled() {
		return context.Canceled
	}
	return nil
}

// A retired registration cannot acquire another sender reference. A copy
// selected before retirement is still accounted as a drop if it cannot send.
func (m *MemoryEventBus) sendReserved(ctx, genCtx context.Context, sub *memorySubscription, event Event) (bool, error) {
	if !sub.reserveSender() {
		return false, context.Canceled
	}
	defer sub.senders.Done()
	return m.sendToSubscription(ctx, genCtx, sub, event)
}

// Sending holds no lifecycle or subscription lock. A racing ready send may
// enter a retired queue, but its reserved sender reference prevents premature
// drain; the copy is counted by the receiver or final drain exactly once.
func (m *MemoryEventBus) sendToSubscription(ctx, genCtx context.Context, sub *memorySubscription, event Event) (bool, error) {
	if err := publicationCanceled(ctx, genCtx, sub); err != nil {
		return false, err
	}
	var sent bool
	switch m.config.DeliveryMode {
	case "block":
		select {
		case sub.eventCh <- event:
			sent = true
		case <-ctx.Done():
		case <-genCtx.Done():
		case <-sub.done:
		}
	case "timeout":
		if m.config.PublishBlockTimeout <= 0 {
			select {
			case sub.eventCh <- event:
				sent = true
			default:
			}
		} else {
			deadline := time.NewTimer(m.config.PublishBlockTimeout)
			select {
			case sub.eventCh <- event:
				sent = true
			case <-deadline.C:
			case <-ctx.Done():
			case <-genCtx.Done():
			case <-sub.done:
			}
			// Keep the version-safe nonblocking drain required by issue #112.
			if !deadline.Stop() {
				select {
				case <-deadline.C:
				default:
				}
			}
		}
	default:
		select {
		case sub.eventCh <- event:
			sent = true
		default:
		}
	}
	return sent, publicationCanceled(ctx, genCtx, sub)
}

// Subscribe registers a handler for a topic
func (m *MemoryEventBus) Subscribe(ctx context.Context, topic string, handler EventHandler) (Subscription, error) {
	return m.subscribe(ctx, topic, handler, false)
}

// SubscribeAsync registers a handler for a topic with asynchronous processing
func (m *MemoryEventBus) SubscribeAsync(ctx context.Context, topic string, handler EventHandler) (Subscription, error) {
	return m.subscribe(ctx, topic, handler, true)
}

// subscribe reserves both the registration operation and the listener under
// the same lifecycle admission as Stop; it cannot add a worker after Wait.
func (m *MemoryEventBus) subscribe(ctx context.Context, topic string, handler EventHandler, isAsync bool) (Subscription, error) {
	generation, err := m.runningGeneration()
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	callerDone := ctx.Done()
	m.lifecycleMu.Lock()
	if !m.runningLocked() || m.generation != generation {
		m.lifecycleMu.Unlock()
		return nil, ErrEventBusNotStarted
	}
	select {
	case <-callerDone:
		m.lifecycleMu.Unlock()
		return nil, canceledCaller(ctx)
	default:
	}
	if handler == nil {
		m.lifecycleMu.Unlock()
		return nil, ErrEventHandlerNil
	}
	genCtx := m.ctx
	sub := &memorySubscription{id: uuid.New().String(), topic: topic, handler: handler, isAsync: isAsync,
		eventCh: make(chan Event, m.config.DefaultEventBufferSize), done: make(chan struct{}), finished: make(chan struct{}), owner: m, generation: m.generation}
	m.topicMutex.Lock()
	_, exists := m.subscriptions[topic]
	if !exists {
		m.subscriptions[topic] = make(map[string]*memorySubscription)
	}
	m.subscriptions[topic][sub.id] = sub
	m.topicMutex.Unlock()
	m.wg.Add(2)
	started := make(chan struct{})
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("handleEvents panic recovered", "error", r, "topic", sub.topic)
			}
		}()
		close(started)
		m.handleEvents(sub)
	}()
	m.lifecycleMu.Unlock()
	defer m.wg.Done()
	if !exists {
		m.emitEvent(ctx, EventTypeTopicCreated, "memory-eventbus", map[string]interface{}{"topic": topic})
	}
	<-started
	if genCtx.Err() != nil {
		sub.retire()
		return nil, ErrEventBusNotStarted
	}
	return sub, nil
}

// removeSubscription never acts by ID alone: an old or foreign handle cannot
// affect a replacement generation. It returns whether this ended a topic.
func (m *MemoryEventBus) removeSubscription(sub *memorySubscription) bool {
	m.topicMutex.Lock()
	defer m.topicMutex.Unlock()
	sub.mutex.Lock()
	defer sub.mutex.Unlock()
	sub.cancelLocked()
	subs := m.subscriptions[sub.topic]
	if subs[sub.id] != sub {
		return false
	}
	delete(subs, sub.id)
	if len(subs) == 0 {
		delete(m.subscriptions, sub.topic)
		return true
	}
	return false
}

// Unsubscribe is registration retirement, not a receipt that an already
// executing callback completed. Its existing short wait is preserved.
func (m *MemoryEventBus) Unsubscribe(ctx context.Context, subscription Subscription) error {
	m.lifecycleMu.Lock()
	if !m.runningLocked() {
		m.lifecycleMu.Unlock()
		return ErrEventBusNotStarted
	}
	sub, ok := subscription.(*memorySubscription)
	if !ok || sub == nil || sub.owner != m || sub.generation != m.generation {
		m.lifecycleMu.Unlock()
		return ErrInvalidSubscriptionType
	}
	m.wg.Add(1)
	m.lifecycleMu.Unlock()
	defer m.wg.Done()
	deleted := sub.retire()
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-sub.finished:
	case <-timer.C:
	case <-ctx.Done():
	}
	if deleted {
		m.emitEvent(ctx, EventTypeTopicDeleted, "memory-eventbus", map[string]interface{}{"topic": sub.topic})
	}
	return nil
}

// Topics returns a list of all active topics
func (m *MemoryEventBus) Topics() []string {
	m.topicMutex.RLock()
	defer m.topicMutex.RUnlock()

	topics := make([]string, 0, len(m.subscriptions))
	for topic := range m.subscriptions {
		topics = append(topics, topic)
	}

	return topics
}

// SubscriberCount returns the number of subscribers for a topic
func (m *MemoryEventBus) SubscriberCount(topic string) int {
	m.topicMutex.RLock()
	defer m.topicMutex.RUnlock()

	if subs, ok := m.subscriptions[topic]; ok {
		return len(subs)
	}

	return 0
}

// claimDelivery is the exact callback-admission boundary, ordered with Stop
// and subscription retirement. A claimed callback runs outside the locks.
func (m *MemoryEventBus) claimDelivery(sub *memorySubscription) bool {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	return m.runningLocked() && sub.owner == m && sub.generation == m.generation && !sub.isCancelled()
}

// handleEvents owns the single reader of this subscription until retirement.
func (m *MemoryEventBus) handleEvents(sub *memorySubscription) {
	defer m.wg.Done()
	defer close(sub.finished)
	defer func() {
		sub.retire() // closes sender admission and wakes blocked sends before Wait
		sub.senders.Wait()
		m.drainSubscription(sub)
	}()
	for {
		if sub.isCancelled() {
			return
		}
		select {
		case <-m.ctx.Done():
			return
		case <-sub.done:
			return
		case event := <-sub.eventCh:
			if sub.isAsync {
				m.queueEventHandler(sub, event)
				continue
			}
			if !m.claimDelivery(sub) {
				atomic.AddUint64(&m.droppedCount, 1)
				return
			}
			m.processEvent(sub, event)
		}
	}
}

// processEvent counts a callback attempt, including handler errors and a
// panic unwinding to the existing goroutine recovery. This is not business
// success or an exactly-once effect receipt.
func (m *MemoryEventBus) processEvent(sub *memorySubscription, event Event) {
	defer atomic.AddUint64(&m.deliveredCount, 1)
	m.emitEvent(m.ctx, EventTypeMessageReceived, "memory-eventbus", map[string]interface{}{"topic": event.Type(), "subscription_id": sub.id})
	if err := sub.handler(m.ctx, event); err != nil {
		m.emitEvent(m.ctx, EventTypeMessageFailed, "memory-eventbus", map[string]interface{}{"topic": event.Type(), "subscription_id": sub.id, "error": err.Error()})
		slog.Error("Event handler failed", "error", err, "topic", event.Type())
	}
}

func (m *MemoryEventBus) queueEventHandler(sub *memorySubscription, event Event) {
	// Admission is rechecked in the worker, not assumed from enqueuing the task.
	select {
	case m.workerPool <- func() {
		if !m.claimDelivery(sub) {
			atomic.AddUint64(&m.droppedCount, 1)
			return
		}
		m.processEvent(sub, event)
	}:
	default:
		atomic.AddUint64(&m.droppedCount, 1)
		slog.Warn("Worker pool task queue full, dropping async event", "topic", event.Type(), "subscription_id", sub.id)
	}
}

// worker is a goroutine that processes events from the worker pool
func (m *MemoryEventBus) worker() {
	defer m.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic recovered in memory eventbus worker", "error", r)
		}
	}()

	for {
		select {
		case <-m.ctx.Done():
			return
		case task := <-m.workerPool:
			task()
		}
	}
}

// drainSubscription counts any events still buffered in the subscriber channel
// as dropped (at-most-once teardown contract, #112). It is safe only when
// called from the owning handler after retirement and sender join — no future
// send can pass admission, and the goroutine is the sole reader.
func (m *MemoryEventBus) drainSubscription(sub *memorySubscription) {
	for {
		select {
		case <-sub.eventCh:
			atomic.AddUint64(&m.droppedCount, 1)
		default:
			return
		}
	}
}

// Stats returns basic delivery stats for monitoring/testing.
func (m *MemoryEventBus) Stats() (delivered uint64, dropped uint64) {
	return atomic.LoadUint64(&m.deliveredCount), atomic.LoadUint64(&m.droppedCount)
}

// storeEventHistory adds an event to the history, capping per-topic history to
// MaxEventQueueSize entries to prevent unbounded memory growth under high volume.
func (m *MemoryEventBus) storeEventHistory(topic string, when time.Time, event Event) {
	m.historyMutex.Lock()
	defer m.historyMutex.Unlock()

	history := m.eventHistory[topic]

	// Evict oldest entry when at capacity (sliding-window / ring-buffer behaviour)
	if len(history) >= m.config.MaxEventQueueSize {
		history = history[len(history)-m.config.MaxEventQueueSize+1:]
	}

	m.eventHistory[topic] = append(history, memoryHistoryEntry{Event: event, when: when})
}

// retentionLoop owns exactly its generation timer. Joining the loop before
// restart prevents a retained old timer/callback from mutating a new generation.
func (m *MemoryEventBus) retentionLoop(ctx context.Context, timer *time.Timer, cleanup func()) {
	defer m.wg.Done()
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if ctx.Err() != nil {
				return
			}
			cleanup()
			if ctx.Err() != nil {
				return
			}
			timer.Reset(24 * time.Hour)
		}
	}
}

// cleanupOldEvents removes events older than retention period
func (m *MemoryEventBus) cleanupOldEvents() {
	cutoff := time.Now().AddDate(0, 0, -m.config.RetentionDays)

	m.historyMutex.Lock()
	defer m.historyMutex.Unlock()

	for topic, events := range m.eventHistory {
		filtered := make([]memoryHistoryEntry, 0, len(events))
		for _, event := range events {
			if event.when.After(cutoff) {
				filtered = append(filtered, event)
			}
		}
		m.eventHistory[topic] = filtered
	}
}
