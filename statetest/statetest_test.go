package statetest

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

var refused = errors.New("test refusal")
var effect = errors.New("wrong effect")

func model() Spec {
	return Spec{
		States: []string{"idle", "done"}, Events: []string{"run", "wait"},
		Cells: []Cell{
			{From: "idle", Event: "run", Outcome: Accept, To: "done", Check: func(before, after Snapshot) error {
				if before.Evidence != "0" || after.Evidence != "1" {
					return effect
				}
				return nil
			}},
			{From: "idle", Event: "wait", Outcome: Exclude, Reason: "external timer not part of this contract"},
			{From: "done", Event: "run", Outcome: Refuse, MatchError: func(err error) bool { return errors.Is(err, refused) }},
			{From: "done", Event: "wait", Outcome: Accept, To: "done", Check: func(before, after Snapshot) error {
				if before != after {
					return effect
				}
				return nil
			}},
		}}
}

func fake(variant string, closes *int) Adapter {
	return Adapter{Name: "fake " + variant, Setup: func(state string) (Driver, error) {
		value := "0"
		if state == "done" {
			value = "1"
		}
		snap := Snapshot{State: state, Evidence: value}
		if variant == "bad setup" {
			snap.State = "unknown"
		}
		reads := 0
		return Driver{
			Apply: func(event string) error {
				if snap.State == "idle" && event == "run" {
					if variant == "wrong target" {
						return nil
					}
					snap.State = "done"
					if variant != "wrong effect" {
						snap.Evidence = "1"
					}
					return nil
				}
				if snap.State == "done" && event == "run" {
					switch variant {
					case "false success":
						return nil
					case "wrong error":
						return effect
					case "mutation on refusal":
						snap.Evidence = "2"
					}
					return refused
				}
				return nil
			},
			Read: func() (Snapshot, error) {
				reads++
				if variant == "read error" && reads == 2 {
					return Snapshot{}, effect
				}
				return snap, nil
			},
			Close: func() error { *closes++; return nil },
		}, nil
	}}
}

func TestMatrixRejectsBrokenAdapters(t *testing.T) {
	for _, tc := range []struct{ variant, want string }{{"wrong target", "expected state"}, {"wrong effect", "effect assertion"}, {"false success", "expected error"}, {"wrong error", "expected error"}, {"mutation on refusal", "mutated owner"}, {"bad setup", "expected state"}, {"read error", "read owner"}} {
		t.Run(tc.variant, func(t *testing.T) {
			closes := 0
			r, err := RunMatrix(model(), fake(tc.variant, &closes))
			if err == nil || !strings.Contains(err.Error(), tc.want) || r.Failed == 0 || closes != 3 {
				t.Fatalf("expected failure %q + all 3 fixtures cleaned, report=%+v error=%v closes=%d", tc.want, r, err, closes)
			}
			if tc.variant == "bad setup" && r.Executed != 0 {
				t.Fatalf("unreachable fixture counted as executed: %+v", r)
			}
		})
	}
}

func TestMatrixAndSequence(t *testing.T) {
	closes := 0
	a := fake("correct", &closes)
	r, err := RunMatrix(model(), a)
	if err != nil || r.Executed != 3 || r.Excluded != 1 || r.Failed != 0 || closes != 3 {
		t.Fatalf("matrix: %+v %v closes=%d", r, err, closes)
	}
	r1, e1 := RunSequence(model(), a, "idle", 4, 50)
	r2, e2 := RunSequence(model(), a, "idle", 4, 50)
	if e1 != nil || e2 != nil || !reflect.DeepEqual(r1, r2) || r1.Executed+r1.Excluded != 50 || closes != 5 {
		t.Fatalf("non-reproducible sequence: %+v %v / %+v %v", r1, e1, r2, e2)
	}
}

func TestInvalidModelNoFixture(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Spec)
	}{
		{"missing", func(s *Spec) { s.Cells = s.Cells[:3] }},
		{"duplicate", func(s *Spec) { s.Cells = append(s.Cells, s.Cells[0]) }},
		{"unknown", func(s *Spec) { s.Cells[0].From = "bogus" }},
		{"missing effect", func(s *Spec) { s.Cells[0].Check = nil }},
		{"missing error", func(s *Spec) { s.Cells[2].MatchError = nil }},
		{"missing reason", func(s *Spec) { s.Cells[1].Reason = "" }},
		{"invalid target", func(s *Spec) { s.Cells[0].To = "bogus" }},
		{"duplicate event", func(s *Spec) { s.Events = append(s.Events, "run") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := model()
			tc.edit(&s)
			closes := 0
			a := fake("correct", &closes)
			a.Setup = func(string) (Driver, error) { t.Fatal("setup before validation"); return Driver{}, nil }
			if _, err := RunMatrix(s, a); err == nil {
				t.Fatal("invalid model accepted")
			}
		})
	}
}

func TestAllExcludedIsNotSuccess(t *testing.T) {
	s := Spec{States: []string{"idle"}, Events: []string{"none"}, Cells: []Cell{{From: "idle", Event: "none", Outcome: Exclude, Reason: "not supported"}}}
	closes := 0
	a := fake("correct", &closes)
	r, err := RunMatrix(s, a)
	if !errors.Is(err, ErrNoExecutableCases) || r.Excluded != 1 || r.Executed != 0 || closes != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = RunSequence(s, a, "idle", 1, 3)
	if !errors.Is(err, ErrNoExecutableCases) || r.Excluded != 3 || r.Executed != 0 || closes != 1 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestSequenceFixtureFailureAccounting(t *testing.T) {
	for _, phase := range []string{"setup", "initial read", "close"} {
		t.Run(phase, func(t *testing.T) {
			closes := 0
			correct := fake("correct", &closes)
			adapter := Adapter{Name: "broken fixture " + phase, Setup: func(state string) (Driver, error) {
				driver, err := correct.Setup(state)
				if err != nil {
					return driver, err
				}
				switch phase {
				case "setup":
					return driver, effect
				case "initial read":
					driver.Read = func() (Snapshot, error) { return Snapshot{}, effect }
				case "close":
					old := driver.Close
					driver.Close = func() error { return errors.Join(old(), effect) }
				}
				return driver, nil
			}}
			report, err := RunSequence(model(), adapter, "done", 4, 3)
			if err == nil || report.Failed != 1 || len(report.FixtureFailures) != 1 || report.FixtureFailures[0].Phase != phase || closes != 1 {
				t.Fatalf("fixture phase %q: report %+v err %v close %d", phase, report, err, closes)
			}
			if phase != "close" && (report.Executed != 0 || len(report.Results) != 0) {
				t.Fatalf("fixture failures fabricated executed events: %+v", report)
			}
			if phase == "close" && report.Executed != 3 {
				t.Fatalf("close failure erased executed events: %+v", report)
			}
		})
	}
}
