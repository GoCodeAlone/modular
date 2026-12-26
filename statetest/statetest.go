// Package statetest exercises independent state models against real test adapters.
// It neither owns application state nor implements runtime transitions.
package statetest

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// Snapshot is detached owner readback, not a model prediction. Evidence should
// canonically encode all relevant state, revisions, history and effect counters.
// Do not include secrets; the harness does not log evidence itself.
type Snapshot struct {
	State    string
	Evidence string
}

// Outcome explicitly declares the disposition of each state/event pair.
type Outcome string

const (
	Accept  Outcome = "accept"
	Refuse  Outcome = "refuse"
	Exclude Outcome = "exclude"
)

// Cell is one independent oracle rule. Accept must assert effects; Refuse must
// match the expected error (e.g. errors.Is) and automatically preserves the
// entire snapshot. Exclude must explain why a pair is outside this contract.
type Cell struct {
	From, Event, To string
	Outcome         Outcome
	Check           func(before, after Snapshot) error
	MatchError      func(error) bool
	Reason          string
}

// Spec declares the complete ordered state × event matrix.
type Spec struct {
	States, Events []string
	Cells          []Cell
}

// Driver executes a real entrypoint and reads back authoritative state.
// Close must clean up the isolated fixture, including on failure.
type Driver struct {
	Apply func(event string) error
	Read  func() (Snapshot, error)
	Close func() error
}

// Adapter creates an independent fixture at a documented state. It must not
// return an expected/model snapshot in place of actual readback.
type Adapter struct {
	Name  string
	Setup func(state string) (Driver, error)
}

// Result records one tested or explicitly excluded occurrence. Error messages
// describe the boundary and intentionally omit raw evidence.
type Result struct {
	From, Event      string
	Outcome          Outcome
	Reason           string
	Executed, Failed bool
}

// FixtureFailure describes a sequence-level failure outside any event.
// No executed event or synthetic state transition is attributed to it.
type FixtureFailure struct {
	Phase, State string
}

// Report distinguishes executed, excluded and failed cases. Failed also counts
// sequence-level fixture failures (setup, initial read or close).
type Report struct {
	Results                    []Result
	FixtureFailures            []FixtureFailure
	Executed, Excluded, Failed int
}

// ErrNoExecutableCases is returned when no applicable rule was exercised.
var ErrNoExecutableCases = errors.New("no executable state cases")
var errInvalidModel = errors.New("invalid state model")
var errInvalidAdapter = errors.New("invalid state adapter")
var errTransition = errors.New("state transition mismatch")

type pair struct{ state, event string }

func names(values []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(values))
	if len(values) == 0 {
		return nil, errInvalidModel
	}
	for _, value := range values {
		if strings.TrimSpace(value) == "" || seen[value] {
			return nil, fmt.Errorf("%w: empty or duplicate name %q", errInvalidModel, value)
		}
		seen[value] = true
	}
	return seen, nil
}

// Validate checks completeness and cell contracts before any fixture is created.
func (s Spec) Validate() error {
	_, err := s.index()
	return err
}

func (s Spec) index() (map[pair]Cell, error) {
	states, err := names(s.States)
	if err != nil {
		return nil, fmt.Errorf("states: %w", err)
	}
	events, err := names(s.Events)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	cells := make(map[pair]Cell, len(s.Cells))
	for _, cell := range s.Cells {
		k := pair{cell.From, cell.Event}
		if !states[k.state] || !events[k.event] {
			return nil, fmt.Errorf("%w: unknown pair %q/%q", errInvalidModel, k.state, k.event)
		}
		if _, ok := cells[k]; ok {
			return nil, fmt.Errorf("%w: duplicate pair %q/%q", errInvalidModel, k.state, k.event)
		}
		valid := false
		switch cell.Outcome {
		case Accept:
			valid = states[cell.To] && cell.Check != nil && cell.MatchError == nil && cell.Reason == ""
		case Refuse:
			valid = cell.To == "" && cell.MatchError != nil && cell.Check == nil && cell.Reason == ""
		case Exclude:
			valid = cell.To == "" && cell.MatchError == nil && cell.Check == nil && strings.TrimSpace(cell.Reason) != ""
		}
		if !valid {
			return nil, fmt.Errorf("%w: malformed pair %q/%q", errInvalidModel, k.state, k.event)
		}
		cells[k] = cell
	}
	for _, state := range s.States {
		for _, event := range s.Events {
			if _, ok := cells[pair{state, event}]; !ok {
				return nil, fmt.Errorf("%w: missing pair %q/%q", errInvalidModel, state, event)
			}
		}
	}
	return cells, nil
}

func (a Adapter) setup(state string) (Driver, error) {
	if strings.TrimSpace(a.Name) == "" || a.Setup == nil {
		return Driver{}, errInvalidAdapter
	}
	driver, err := a.Setup(state)
	if err != nil {
		if driver.Close != nil {
			err = errors.Join(err, driver.Close())
		}
		return Driver{}, fmt.Errorf("adapter %q setup %q: %w", a.Name, state, err)
	}
	if driver.Read == nil || driver.Apply == nil || driver.Close == nil {
		if driver.Close != nil {
			return Driver{}, errors.Join(errInvalidAdapter, driver.Close())
		}
		return Driver{}, errInvalidAdapter
	}
	return driver, nil
}

func read(driver Driver, state string) (Snapshot, error) {
	actual, err := driver.Read()
	if err != nil {
		return Snapshot{}, fmt.Errorf("read owner: %w", err)
	}
	if actual.State != state || actual.Evidence == "" {
		return Snapshot{}, fmt.Errorf("%w: expected state %q and nonempty evidence; got state %q", errTransition, state, actual.State)
	}
	return actual, nil
}

func step(driver Driver, cell Cell) (bool, error) {
	before, err := read(driver, cell.From)
	if err != nil {
		return false, err
	}
	applyErr := driver.Apply(cell.Event)
	target := cell.To
	if cell.Outcome == Refuse {
		target = cell.From
	}
	after, err := read(driver, target)
	if err != nil {
		return true, err
	}
	if cell.Outcome == Refuse {
		if applyErr == nil || !cell.MatchError(applyErr) {
			return true, fmt.Errorf("%w: refused event did not return expected error", errTransition)
		}
		if before != after {
			return true, fmt.Errorf("%w: refusal mutated owner snapshot", errTransition)
		}
		return true, nil
	}
	if applyErr != nil {
		return true, fmt.Errorf("%w: accepted event returned error: %w", errTransition, applyErr)
	}
	if err := cell.Check(before, after); err != nil {
		return true, fmt.Errorf("accepted effect assertion: %w", err)
	}
	return true, nil
}

func (r *Report) record(cell Cell, executed bool, err error) {
	result := Result{From: cell.From, Event: cell.Event, Outcome: cell.Outcome, Reason: cell.Reason, Executed: executed, Failed: err != nil}
	r.Results = append(r.Results, result)
	if cell.Outcome == Exclude {
		r.Excluded++
	} else if executed {
		r.Executed++
	}
	if err != nil {
		r.Failed++
	}
}

func runFixture(driver Driver, cell Cell) (executed bool, err error) {
	defer func() { err = errors.Join(err, driver.Close()) }()
	return step(driver, cell)
}

// RunMatrix exercises every applicable cell in a fresh fixture, including
// refused edges, and reports excluded pairs separately.
func RunMatrix(s Spec, a Adapter) (Report, error) {
	var report Report
	cells, err := s.index()
	if err != nil {
		return report, err
	}
	if strings.TrimSpace(a.Name) == "" || a.Setup == nil {
		return report, errInvalidAdapter
	}
	var errs []error
	for _, state := range s.States {
		for _, event := range s.Events {
			cell := cells[pair{state, event}]
			if cell.Outcome == Exclude {
				report.record(cell, false, nil)
				continue
			}
			driver, err := a.setup(state)
			var executed bool
			if err == nil {
				executed, err = runFixture(driver, cell)
			}
			report.record(cell, executed, err)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s %s/%s: %w", a.Name, state, event, err))
			}
		}
	}
	if report.Executed == 0 {
		errs = append(errs, ErrNoExecutableCases)
	}
	return report, errors.Join(errs...)
}

func (r *Report) fixtureFailure(phase, state string) {
	r.FixtureFailures = append(r.FixtureFailures, FixtureFailure{Phase: phase, State: state})
	r.Failed++
}

// RunSequence applies a reproducible bounded sequence against one fixture.
// Excluded draws are counted without advancing the model or calling Apply.
// It stops on the first failure with seed and zero-based step in the error.
func RunSequence(s Spec, a Adapter, initial string, seed uint64, steps int) (report Report, err error) {
	cells, err := s.index()
	if err != nil {
		return report, err
	}
	if steps <= 0 {
		return report, ErrNoExecutableCases
	}
	if _, ok := cells[pair{initial, s.Events[0]}]; !ok {
		return report, fmt.Errorf("%w: unknown initial state %q", errInvalidModel, initial)
	}
	driver, err := a.setup(initial)
	if err != nil {
		report.fixtureFailure("setup", initial)
		return report, err
	}
	state := initial
	defer func() {
		if closeErr := driver.Close(); closeErr != nil {
			report.fixtureFailure("close", state)
			err = errors.Join(err, fmt.Errorf("%s sequence fixture close: %w", a.Name, closeErr))
		}
	}()
	if _, err = read(driver, initial); err != nil {
		report.fixtureFailure("initial read", initial)
		return report, err
	}
	// Hash seed/step for a stable, deterministic event schedule, not security.
	var draw [16]byte
	binary.BigEndian.PutUint64(draw[:8], seed)
	for i := range steps {
		binary.BigEndian.PutUint64(draw[8:], uint64(i))
		digest := sha256.Sum256(draw[:])
		cell := cells[pair{state, s.Events[binary.BigEndian.Uint64(digest[:8])%uint64(len(s.Events))]}]
		if cell.Outcome == Exclude {
			report.record(cell, false, nil)
			continue
		}
		executed, stepErr := step(driver, cell)
		report.record(cell, executed, stepErr)
		if stepErr != nil {
			return report, fmt.Errorf("%s seed=%d step=%d %s/%s: %w", a.Name, seed, i, state, cell.Event, stepErr)
		}
		if cell.Outcome == Accept {
			state = cell.To
		}
	}
	if report.Executed == 0 {
		return report, ErrNoExecutableCases
	}
	return report, nil
}
