package modular

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GoCodeAlone/modular/statetest"
	cloudevents "github.com/cloudevents/sdk-go/v2"
)

var errStartupCleanupFixture = errors.New("synthetic cleanup failed")
var errStartupMatrix = errors.New("failed-start evidence mismatch")

type startupEvidence struct {
	Trace     []string
	Held      [4]bool
	Starts    [4]int
	Cancelled bool
	Result    string
}
type startupScenario struct {
	mu              sync.Mutex
	evidence        startupEvidence
	modules         [4]*startupOwnerProbe
	app             *StdApplication
	flight, release chan struct{}
	finished        chan error
}
type startupOwnerProbe struct {
	testModule
	fixture                     *startupScenario
	index                       int
	startErr, drainErr, stopErr error
	block, blockDrain           bool
}

func (m *startupOwnerProbe) Init(Application) error {
	m.fixture.mu.Lock()
	defer m.fixture.mu.Unlock()
	m.fixture.evidence.Trace = append(m.fixture.evidence.Trace, "init "+m.name)
	m.fixture.evidence.Held[m.index] = true
	return nil
}
func (m *startupOwnerProbe) Start(_ context.Context) error {
	m.fixture.mu.Lock()
	defer m.fixture.mu.Unlock()
	m.fixture.evidence.Trace = append(m.fixture.evidence.Trace, "start "+m.name)
	m.fixture.evidence.Starts[m.index]++
	return m.startErr
}
func (m *startupOwnerProbe) PreStop(context.Context) error {
	f := m.fixture
	f.mu.Lock()
	f.evidence.Trace = append(f.evidence.Trace, "drain "+m.name)
	block := m.blockDrain
	f.mu.Unlock()
	if block {
		close(f.flight)
		<-f.release
	}
	return m.drainErr
}
func (m *startupOwnerProbe) Stop(context.Context) error {
	f := m.fixture
	f.mu.Lock()
	f.evidence.Trace = append(f.evidence.Trace, "stop "+m.name)
	block := m.block
	f.mu.Unlock()
	if block {
		close(f.flight)
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.stopErr == nil {
		f.evidence.Held[m.index] = false
		f.evidence.Starts[m.index] = 0
	}
	return m.stopErr
}

type retryableStartupOwner struct{ *startupOwnerProbe }

func (*retryableStartupOwner) FailedStartStopRetrySafe() {}

func newStartupScenario() (*startupScenario, error) {
	f := &startupScenario{flight: make(chan struct{}), release: make(chan struct{}), finished: make(chan error, 1)}
	names := []string{"base", "worker", "partial", "client"}
	var modules []Module
	for i, name := range names {
		deps := []string(nil)
		if i > 0 {
			deps = []string{names[i-1]}
		}
		m := &startupOwnerProbe{testModule: testModule{name: name, dependencies: deps}, fixture: f, index: i}
		f.modules[i] = m
		modules = append(modules, &retryableStartupOwner{m})
	}
	a, err := NewApplication(WithLogger(nopLogger{}), WithModules(modules...))
	if err != nil {
		return nil, err
	}
	f.app = a.(*StdApplication)
	f.app.SetConfigFeeders([]Feeder{})
	f.app.phaseChangeHook = func(_, next AppPhase) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.evidence.Trace = append(f.evidence.Trace, next.String())
	}
	if err = f.app.Init(); err != nil {
		return nil, err
	}
	return f, nil
}
func (f *startupScenario) arm(graph bool) {
	if graph {
		f.modules[3].dependencies = []string{"absent"}
	} else {
		f.modules[2].startErr = ErrModuleStartFailed
	}
}
func (f *startupScenario) evidenceSnapshot() (statetest.Snapshot, error) {
	f.app.lifecycleMu.Lock()
	failed, busy := f.app.failedStart != nil, f.app.lifecycleBusy
	f.app.lifecycleMu.Unlock()
	phase := f.app.Phase()
	state := "initialized"
	switch {
	case failed && busy:
		state = "flight"
	case failed && phase == PhaseStopped:
		state = "clean"
	case failed:
		state = "pending"
	case phase == PhaseStopped:
		state = "ordinary-stopped"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ev := f.evidence
	ev.Cancelled = f.app.ctx != nil && f.app.ctx.Err() != nil
	data, err := json.Marshal(ev)
	return statetest.Snapshot{State: state, Evidence: string(data)}, err
}
func startupClass(err error, graph bool) string {
	if err == nil {
		return "ok"
	}
	primary := ErrModuleStartFailed
	if graph {
		primary = ErrModuleDependencyMissing
	}
	switch {
	case errors.Is(err, primary) && errors.Is(err, errStartupCleanupFixture):
		return "primary+cleanup"
	case errors.Is(err, primary):
		return "primary"
	case errors.Is(err, errStartupCleanupFixture):
		return "cleanup"
	default:
		return "unexpected"
	}
}
func startupStateAdapter(graph bool) statetest.Adapter {
	name := "partial starter"
	if graph {
		name = "dependency resolution"
	}
	return statetest.Adapter{Name: name, Setup: func(state string) (statetest.Driver, error) {
		f, err := newStartupScenario()
		if err != nil {
			return statetest.Driver{}, err
		}
		var flightStarted bool
		var releaseOnce sync.Once

		closeFixture := func() error {
			if flightStarted {
				releaseOnce.Do(func() { close(f.release) })
				select {
				case <-f.finished:
				case <-time.After(5 * time.Second):
					return errStartupMatrix
				}
			}
			f.modules[0].stopErr = nil
			return f.app.Stop()
		}
		if state != "initialized" {
			f.arm(graph)
			if state == "pending" {
				f.modules[0].stopErr = errStartupCleanupFixture
			}
			if state == "flight" {
				f.modules[3].block = true
				flightStarted = true
				go func() { f.finished <- f.app.Start() }()
				select {
				case <-f.flight:
				case <-time.After(5 * time.Second):
					return statetest.Driver{Close: closeFixture}, errStartupMatrix
				}
			} else {
				err = f.app.Start()
				want := "primary"
				if state == "pending" {
					want = "primary+cleanup"
				}
				if startupClass(err, graph) != want {
					return statetest.Driver{Close: closeFixture}, fmt.Errorf("%w: setup %s", errStartupMatrix, state)
				}
				f.evidence.Result = want
			}
		}
		return statetest.Driver{Read: f.evidenceSnapshot, Close: closeFixture, Apply: func(event string) error {
			// Refusals must precede injection; do not mutate probe configuration
			// while measuring an unchanged failed or busy owner.
			if state == "flight" || ((state == "clean" || state == "pending") && (event == "init" || event == "start")) {
				switch event {
				case "init":
					return f.app.Init()
				case "start":
					return f.app.Start()
				default:
					return f.app.Stop()
				}
			}
			switch event {
			case "init":
				err = f.app.Init()
			case "start":
				f.arm(graph)
				err = f.app.Start()
			case "stop-ok":
				if state != "clean" {
					f.modules[0].stopErr = nil
				}
				err = f.app.Stop()
			case "stop-error":
				f.modules[0].stopErr = errStartupCleanupFixture
				err = f.app.Stop()
			}
			class := startupClass(err, graph)
			if class == "unexpected" {
				return err
			}
			f.evidence.Result = class
			return nil
		}}, nil
	}}
}
func TestFailedStartStateMatrix(t *testing.T) {
	for _, graph := range []bool{false, true} {
		t.Run(fmt.Sprintf("graph=%t", graph), func(t *testing.T) {
			spec := statetest.Spec{States: []string{"initialized", "pending", "clean", "flight", "ordinary-stopped"}, Events: []string{"init", "start", "stop-ok", "stop-error"}}
			for _, state := range spec.States {
				for _, event := range spec.Events {
					c := statetest.Cell{From: state, Event: event}
					switch {
					case state == "ordinary-stopped":
						c.Outcome = statetest.Exclude
						c.Reason = "ordinary stopped lifecycle is covered separately"
					case state == "flight":
						c.Outcome = statetest.Refuse
						c.MatchError = func(err error) bool { return errors.Is(err, ErrApplicationLifecycleBusy) }
					case state != "initialized" && (event == "init" || event == "start"):
						c.Outcome = statetest.Refuse
						c.MatchError = func(err error) bool { return errors.Is(err, ErrApplicationFailedStart) }
					default:
						c.Outcome = statetest.Accept
						c.To = state
						if state == "initialized" && event == "start" || state == "pending" && event == "stop-ok" {
							c.To = "clean"
						}
						if state == "initialized" && (event == "stop-ok" || event == "stop-error") {
							c.To = "ordinary-stopped"
						}
						c.Check = func(before, after statetest.Snapshot) error {
							var b, a startupEvidence
							if err := json.Unmarshal([]byte(before.Evidence), &b); err != nil {
								return err
							}
							if err := json.Unmarshal([]byte(after.Evidence), &a); err != nil {
								return err
							}
							b.Result = "ok"
							switch {
							case state == "initialized" && event == "start":
								b.Trace = append(b.Trace, "starting")
								if !graph {
									b.Trace = append(b.Trace, "start base", "start worker", "start partial")
								}
								b.Trace = append(b.Trace, "draining")
								if !graph {
									b.Trace = append(b.Trace, "drain worker", "drain base")
								}
								b.Trace = append(b.Trace, "stopping", "stop client", "stop partial", "stop worker", "stop base", "stopped")
								b.Held = [4]bool{}
								b.Starts = [4]int{}
								b.Cancelled = true
								b.Result = "primary"
							case state == "initialized" && event != "init":
								b.Trace = append(b.Trace, "draining", "drain client", "drain partial", "drain worker", "drain base", "stopping", "stop client", "stop partial", "stop worker", "stop base", "stopped")
								b.Held = [4]bool{}
								if event == "stop-error" {
									b.Held[0] = true
									b.Result = "cleanup"
								}
							case state == "pending":
								b.Trace = append(b.Trace, "stop base")
								if event == "stop-ok" {
									b.Trace = append(b.Trace, "stopped")
									b.Held[0] = false
									b.Starts[0] = 0
								} else {
									b.Result = "cleanup"
								}
							}
							if !reflect.DeepEqual(b, a) {
								return errStartupMatrix
							}
							return nil
						}
					}
					spec.Cells = append(spec.Cells, c)
				}
			}
			report, err := statetest.RunMatrix(spec, startupStateAdapter(graph))
			if err != nil || report.Executed != 16 || report.Excluded != 4 || report.Failed != 0 {
				t.Fatalf("matrix %+v: %v", report, err)
			}
		})
	}
}

func TestFailedStartUnmarkedStopErrorRetainsOwner(t *testing.T) {
	f := &startupScenario{}
	m := &startupOwnerProbe{testModule: testModule{name: "unmarked"}, fixture: f, index: 0, startErr: ErrModuleStartFailed, stopErr: errStartupCleanupFixture}
	a, err := NewApplication(WithLogger(nopLogger{}), WithModules(m))
	if err != nil {
		t.Fatal(err)
	}
	app := a.(*StdApplication)
	app.SetConfigFeeders([]Feeder{})
	if err = app.Init(); err != nil {
		t.Fatal(err)
	}
	err = app.Start()
	if !errors.Is(err, ErrModuleStartFailed) || !errors.Is(err, errStartupCleanupFixture) || !errors.Is(err, ErrFailedStartCleanupPending) {
		t.Fatal(err)
	}
	m.stopErr = nil
	before := slices.Clone(f.evidence.Trace)
	if err = app.Stop(); !errors.Is(err, ErrFailedStartCleanupPending) || !reflect.DeepEqual(before, f.evidence.Trace) || !f.evidence.Held[0] {
		t.Fatal("unmarked retry changed ownership", err)
	}
	if err = app.Run(); !errors.Is(err, ErrApplicationFailedStart) || !reflect.DeepEqual(before, f.evidence.Trace) {
		t.Fatal("failed instance admitted Run", err)
	}
}

func TestFailedStartTimeoutRetainsExactFlightAndLateNil(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, err := newStartupScenario()
		if err != nil {
			t.Fatal(err)
		}
		f.app.drainTimeout = time.Second
		f.arm(false)
		f.modules[1].blockDrain = true
		go func() { f.finished <- f.app.Start() }()
		<-f.flight
		synctest.Wait()
		err = <-f.finished
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrFailedStartCleanupPending) || !errors.Is(err, ErrModuleStartFailed) {
			t.Fatal(err)
		}
		before := slices.Clone(f.evidence.Trace)
		if err = f.app.Stop(); !errors.Is(err, ErrFailedStartCleanupPending) || !reflect.DeepEqual(before, f.evidence.Trace) {
			t.Fatal("active drain duplicated or dependency stopped", err)
		}
		close(f.release)
		synctest.Wait()
		if err = f.app.Stop(); !errors.Is(err, ErrFailedStartCleanupPending) || !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(before, f.evidence.Trace) || f.app.Phase() == PhaseStopped {
			t.Fatal("late nil falsely released custody", err)
		}
	})
}

func TestFailedStartGraphReplacementStopsFrozenOwnerOnly(t *testing.T) {
	f, err := newStartupScenario()
	if err != nil {
		t.Fatal(err)
	}
	replacementEvidence := &startupScenario{}
	replacement := &startupOwnerProbe{testModule: testModule{name: "client", dependencies: []string{"partial"}}, fixture: replacementEvidence, index: 3}
	f.app.RegisterModule(replacement)
	if err = f.app.Start(); !errors.Is(err, errStartupGraphDrift) || f.app.Phase() != PhaseStopped || f.evidence.Held != [4]bool{} || f.evidence.Starts != [4]int{} || len(replacementEvidence.evidence.Trace) != 0 {
		t.Fatal("graph replacement accepted or frozen ownership leaked", err)
	}
	if err = f.app.Start(); !errors.Is(err, ErrApplicationFailedStart) {
		t.Fatal("failed ownership generation restarted", err)
	}
	fresh, err := newStartupScenario()
	if err != nil {
		t.Fatal(err)
	}
	if err = fresh.app.Start(); err != nil {
		t.Fatal(err)
	}
	if err = fresh.app.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestFailedStartRunUsesSameAutomaticCleanup(t *testing.T) {
	f, err := newStartupScenario()
	if err != nil {
		t.Fatal(err)
	}
	f.arm(false)
	if err = f.app.Run(); !errors.Is(err, ErrModuleStartFailed) || f.app.Phase() != PhaseStopped || f.evidence.Held != [4]bool{} {
		t.Fatal("Run did not own failed startup cleanup", err)
	}
	before := slices.Clone(f.evidence.Trace)
	if err = f.app.Stop(); err != nil || !reflect.DeepEqual(before, f.evidence.Trace) {
		t.Fatal("Run duplicated cleanup", err)
	}
}

func TestFailedStartAggregatesKnownErrorsAndRetriesOnlyOutstanding(t *testing.T) {
	f, err := newStartupScenario()
	if err != nil {
		t.Fatal(err)
	}
	f.arm(false)
	drainErr := errors.New("drain sentinel")
	partialErr := errors.New("partial stop sentinel")
	workerErr := errors.New("worker stop sentinel")
	f.modules[0].drainErr = drainErr
	f.modules[2].stopErr = partialErr
	f.modules[1].stopErr = workerErr
	err = f.app.Start()
	for _, cause := range []error{ErrModuleStartFailed, drainErr, partialErr, workerErr, ErrFailedStartCleanupPending} {
		if !errors.Is(err, cause) {
			t.Fatalf("lost cause %v: %v", cause, err)
		}
	}
	last := -1
	for _, cause := range []error{ErrModuleStartFailed, drainErr, partialErr, workerErr} {
		idx := strings.Index(err.Error(), cause.Error())
		if idx <= last {
			t.Fatal("cleanup cause order", err)
		}
		last = idx
	}
	before := len(f.evidence.Trace)
	f.modules[2].stopErr = nil
	f.modules[1].stopErr = nil
	if err = f.app.Stop(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.evidence.Trace[before:], []string{"stop partial", "stop worker", "stopped"}) || f.evidence.Held != [4]bool{} {
		t.Fatal("cleanup repeated resolved owner or lost pending ownership", f.evidence.Trace[before:])
	}
}

func TestFailedStartLegacyDirectStartOnlyStopsAttemptedOwners(t *testing.T) {
	f := &startupScenario{}
	first := &startupOwnerProbe{testModule: testModule{name: "a"}, fixture: f, index: 0}
	failed := &startupOwnerProbe{testModule: testModule{name: "b", dependencies: []string{"a"}}, fixture: f, index: 1, startErr: ErrModuleStartFailed}
	unreached := &startupOwnerProbe{testModule: testModule{name: "c", dependencies: []string{"b"}}, fixture: f, index: 2}
	a, err := NewApplication(WithLogger(nopLogger{}), WithModules(first, failed, unreached))
	if err != nil {
		t.Fatal(err)
	}
	app := a.(*StdApplication)
	err = app.Start()
	if !errors.Is(err, ErrModuleStartFailed) || app.Phase() != PhaseStopped || !reflect.DeepEqual(f.evidence.Trace, []string{"start a", "start b", "drain a", "stop b", "stop a"}) {
		t.Fatal("legacy start cleaned unreached owner or leaked attempted owner", err, f.evidence.Trace)
	}
}

type startupWithoutStop struct {
	ctx context.Context
}

func (*startupWithoutStop) Name() string           { return "no-stop" }
func (*startupWithoutStop) Init(Application) error { return nil }

func (m *startupWithoutStop) Start(ctx context.Context) error {
	m.ctx = ctx
	return ErrModuleStartFailed
}
func TestFailedStartWithoutDeclaredCleanupRetainsUnresolvedCustody(t *testing.T) {
	m := &startupWithoutStop{}
	a, err := NewApplication(WithLogger(nopLogger{}), WithModules(m))
	if err != nil {
		t.Fatal(err)
	}
	app := a.(*StdApplication)
	err = app.Start()
	if !errors.Is(err, ErrModuleStartFailed) || !errors.Is(err, ErrFailedStartCleanupPending) || !errors.Is(m.ctx.Err(), context.Canceled) || app.Phase() == PhaseStopped {
		t.Fatal("cancellation silently certified release", err)
	}
	if err = app.Stop(); !errors.Is(err, ErrFailedStartCleanupPending) {
		t.Fatal(err)
	}
}

type startupConstructedOwner struct {
	*startupOwnerProbe
	replacement Module
}

func (m *startupConstructedOwner) Constructor() ModuleConstructor {
	return func(Application, map[string]any) (Module, error) { return m.replacement, nil }
}
func TestFailedStartCapturesPostInjectionOwnerSequentialAndParallel(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		t.Run(fmt.Sprintf("parallel=%t", parallel), func(t *testing.T) {
			f, uninitialized := &startupScenario{}, &startupScenario{}
			actual := &startupOwnerProbe{testModule: testModule{name: "a"}, fixture: f, index: 0}
			placeholder := &startupOwnerProbe{testModule: testModule{name: "a"}, fixture: uninitialized, index: 0}
			failed := &startupOwnerProbe{testModule: testModule{name: "b"}, fixture: f, index: 1, startErr: ErrModuleStartFailed}
			options := []Option{WithLogger(nopLogger{}), WithModules(&startupConstructedOwner{startupOwnerProbe: placeholder, replacement: actual}, failed)}
			if parallel {
				options = append(options, WithParallelInit())
			}
			a, err := NewApplication(options...)
			if err != nil {
				t.Fatal(err)
			}
			app := a.(*StdApplication)
			app.SetConfigFeeders([]Feeder{})
			if err = app.Init(); err != nil {
				t.Fatal(err)
			}
			before := len(f.evidence.Trace)
			if err = app.Start(); !errors.Is(err, ErrModuleStartFailed) || app.Phase() != PhaseStopped || f.evidence.Held != [4]bool{} || len(uninitialized.evidence.Trace) != 0 || !reflect.DeepEqual(f.evidence.Trace[before:], []string{"start a", "start b", "drain a", "stop b", "stop a"}) {
				t.Fatal("post-injection owner or reverse custody incorrect", err, f.evidence.Trace, uninitialized.evidence.Trace)
			}
		})
	}
}

type startupObservableProbe struct {
	*startupOwnerProbe
	registrations int
}

func (m *startupObservableProbe) RegisterObservers(Subject) error                  { m.registrations++; return nil }
func (*startupObservableProbe) EmitEvent(context.Context, cloudevents.Event) error { return nil }
func (*startupObservableProbe) GetRegisteredEventTypes() []string                  { return nil }
func TestFailedStartObservableRefusesInitAndRegistrationBeforeEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &startupScenario{}
		m := &startupObservableProbe{startupOwnerProbe: &startupOwnerProbe{testModule: testModule{name: "probe"}, fixture: f, startErr: ErrModuleStartFailed}}
		app := NewObservableApplication(NewStdConfigProvider(nil), nopLogger{})
		app.SetConfigFeeders([]Feeder{})
		app.RegisterModule(m)
		synctest.Wait()
		var mu sync.Mutex
		events := 0
		observer := NewFunctionalObserver("failed-start-observer", func(context.Context, cloudevents.Event) error { mu.Lock(); defer mu.Unlock(); events++; return nil })
		if err := app.RegisterObserver(observer); err != nil {
			t.Fatal(err)
		}
		if err := app.Init(); err != nil {
			t.Fatal(err)
		}
		if err := app.Start(); !errors.Is(err, ErrModuleStartFailed) {
			t.Fatal(err)
		}
		synctest.Wait()
		mu.Lock()
		before := events
		mu.Unlock()
		if m.registrations != 1 {
			t.Fatal("unexpected observer registration")
		}
		if err := app.Init(); !errors.Is(err, ErrApplicationFailedStart) {
			t.Fatal(err)
		}
		app.RegisterModule(&startupWithoutStop{})
		synctest.Wait()
		mu.Lock()
		after := events
		mu.Unlock()
		if m.registrations != 1 || app.GetModule("no-stop") != nil || after != before {
			t.Fatal("refused operations emitted registration/admission effects")
		}
	})
}

func TestLifecycleConfigLoadedRegistrationPreservesPreGraphBehavior(t *testing.T) {
	f := &startupScenario{}
	m := &startupOwnerProbe{testModule: testModule{name: "hook-module"}, fixture: f}
	a, err := NewApplication(WithLogger(nopLogger{}))
	if err != nil {
		t.Fatal(err)
	}
	app := a.(*StdApplication)
	app.SetConfigFeeders([]Feeder{})
	app.OnConfigLoaded(func(a Application) error { a.RegisterModule(m); return nil })
	if err = app.Init(); err != nil {
		t.Fatal(err)
	}
	if err = app.Start(); err != nil {
		t.Fatal(err)
	}
	if err = app.Stop(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.evidence.Trace, []string{"init hook-module", "start hook-module", "drain hook-module", "stop hook-module"}) {
		t.Fatal(f.evidence.Trace)
	}
}

// This value itself is noncomparable. Ownership must use registration identity,
// never interface equality, including on the real initialized path.
type startupDrainOnly struct {
	dependencies []string
	probe        *startupDrainOnlyProbe
}
type startupDrainOnlyProbe struct {
	held               bool
	drains             int
	startErr, drainErr error
}

func (m startupDrainOnly) Name() string                { return "drain-only" }
func (m startupDrainOnly) Dependencies() []string      { return m.dependencies }
func (m startupDrainOnly) Init(Application) error      { m.probe.held = true; return nil }
func (m startupDrainOnly) Start(context.Context) error { return m.probe.startErr }
func (m startupDrainOnly) PreStop(context.Context) error {
	m.probe.drains++
	if m.probe.drainErr == nil {
		m.probe.held = false
	}
	return m.probe.drainErr
}
func (startupDrainOnly) FailedStartDrainRetrySafe() {}

func TestFailedStartDrainOnlyNoncomparableOwner(t *testing.T) {
	for _, tc := range []struct {
		name               string
		startErr, drainErr error
		wantDrains         int
		wantPending        bool
	}{
		{"confirmed", nil, nil, 1, false},
		{"known-error-retry", nil, errStartupCleanupFixture, 1, true},
		{"failed-starter-no-eligible-drain", ErrModuleStartFailed, nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &startupDrainOnlyProbe{startErr: tc.startErr, drainErr: tc.drainErr}
			m := startupDrainOnly{dependencies: []string{}, probe: probe}
			f := &startupScenario{}
			later := &startupOwnerProbe{testModule: testModule{name: "later", dependencies: []string{"drain-only"}}, fixture: f, startErr: ErrModuleStartFailed}
			a, err := NewApplication(WithLogger(nopLogger{}), WithModules(m, later))
			if err != nil {
				t.Fatal(err)
			}
			app := a.(*StdApplication)
			app.SetConfigFeeders([]Feeder{})
			if err = app.Init(); err != nil {
				t.Fatal(err)
			}
			err = app.Start()
			if !errors.Is(err, ErrModuleStartFailed) || errors.Is(err, ErrFailedStartCleanupPending) != tc.wantPending || probe.drains != tc.wantDrains || probe.held != tc.wantPending || (app.Phase() == PhaseStopped) == tc.wantPending {
				t.Fatalf("failed-start custody: phase=%v held=%v drains=%d err=%v", app.Phase(), probe.held, probe.drains, err)
			}
			if tc.drainErr != nil && !errors.Is(err, tc.drainErr) {
				t.Fatal("lost drain cause", err)
			}
			probe.drainErr = nil
			for range 2 {
				err = app.Stop()
				if tc.startErr != nil {
					if !errors.Is(err, ErrFailedStartCleanupPending) || !probe.held || probe.drains != 0 || app.Phase() == PhaseStopped {
						t.Fatal("failed starter drained without authority", err)
					}
				} else {
					want := tc.wantDrains
					if tc.drainErr != nil {
						want++
					}
					if err != nil || probe.held || probe.drains != want || app.Phase() != PhaseStopped {
						t.Fatal("drain-only release/retry not exact", err, probe.drains)
					}
				}
			}
		})
	}
}

type startupExceptionalStop struct {
	*retryableStartupOwner
	effect func() error
	calls  int
}

func (m *startupExceptionalStop) Stop(context.Context) error {
	m.calls++
	return m.effect()
}
func TestFailedStartUnknownCleanupNeverAuthorizesRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		effect func() error
		cause  error
	}{
		{"own-deadline", func() error { return context.DeadlineExceeded }, context.DeadlineExceeded},
		{"wrapped-cancel", func() error { return fmt.Errorf("own operation: %w", context.Canceled) }, context.Canceled},
		{"panic", func() error { panic("synthetic cleanup panic") }, ErrFailedStartCleanupPending},
		{"goexit", func() error { runtime.Goexit(); return nil }, ErrFailedStartCleanupPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &startupScenario{}
			first := &startupOwnerProbe{testModule: testModule{name: "base"}, fixture: f, index: 0}
			failed := &startupExceptionalStop{retryableStartupOwner: &retryableStartupOwner{&startupOwnerProbe{testModule: testModule{name: "failed", dependencies: []string{"base"}}, fixture: f, index: 1, startErr: ErrModuleStartFailed}}, effect: tc.effect}
			a, err := NewApplication(WithLogger(nopLogger{}), WithModules(first, failed))
			if err != nil {
				t.Fatal(err)
			}
			app := a.(*StdApplication)
			app.SetConfigFeeders([]Feeder{})
			if err = app.Init(); err != nil {
				t.Fatal(err)
			}
			err = app.Start()
			if !errors.Is(err, ErrModuleStartFailed) || !errors.Is(err, tc.cause) || !errors.Is(err, ErrFailedStartCleanupPending) || failed.calls != 1 || !f.evidence.Held[0] || app.Phase() == PhaseStopped {
				t.Fatal("unknown cleanup falsely released, lost cause, or touched prerequisite", err)
			}
			failed.effect = func() error { return nil }
			before := slices.Clone(f.evidence.Trace)
			for range 2 {
				if err = app.Stop(); !errors.Is(err, ErrFailedStartCleanupPending) || failed.calls != 1 || !f.evidence.Held[0] || !reflect.DeepEqual(before, f.evidence.Trace) || app.Phase() == PhaseStopped {
					t.Fatal("unknown cleanup retried or advanced custody", err)
				}
			}
		})
	}
}
