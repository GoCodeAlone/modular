package modular

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/GoCodeAlone/modular/statetest"
)

var errAppLifecycleEvidence = errors.New("unexpected application phase trace")

type appMatrixEvidence struct {
	Trace                    []string
	Init, Start, Drain, Stop int
	Cancelled                bool
}

type appMatrixModule struct {
	testModule
	evidence *appMatrixEvidence
	ctx      context.Context
}

func (m *appMatrixModule) Init(Application) error { m.evidence.Init++; return nil }
func (m *appMatrixModule) Start(ctx context.Context) error {
	m.evidence.Start++
	m.ctx = ctx
	return nil
}
func (m *appMatrixModule) PreStop(context.Context) error { m.evidence.Drain++; return nil }
func (m *appMatrixModule) Stop(context.Context) error    { m.evidence.Stop++; return nil }

func TestApplicationDocumentedStateMatrix(t *testing.T) {
	states := []string{"created", "initialized", "running", "stopped"}
	spec := statetest.Spec{States: states, Events: []string{"init", "start", "stop"}}
	expected := map[string]struct {
		to    string
		trace []string
	}{
		"created/init":      {"initialized", []string{"initializing", "initialized"}},
		"initialized/start": {"running", []string{"starting", "running"}},
		"running/stop":      {"stopped", []string{"draining", "stopping", "stopped"}},
	}
	for _, state := range states {
		for _, event := range spec.Events {
			rule, ok := expected[state+"/"+event]
			cell := statetest.Cell{From: state, Event: event, Outcome: statetest.Exclude, Reason: "legacy phase admission policy unresolved (#362); only documented normal lifecycle in this adapter"}
			if ok {
				cell.Outcome = statetest.Accept
				cell.To = rule.to
				cell.Reason = ""
				cell.Check = func(before, after statetest.Snapshot) error {
					var b, a appMatrixEvidence
					if err := json.Unmarshal([]byte(before.Evidence), &b); err != nil {
						return err
					}
					if err := json.Unmarshal([]byte(after.Evidence), &a); err != nil {
						return err
					}
					b.Trace = append(b.Trace, rule.trace...)
					switch event {
					case "init":
						b.Init++
					case "start":
						b.Start++
					case "stop":
						b.Drain++
						b.Stop++
						b.Cancelled = true
					}
					if !reflect.DeepEqual(b, a) {
						return errAppLifecycleEvidence
					}
					return nil
				}
			}
			spec.Cells = append(spec.Cells, cell)
		}
	}
	adapter := statetest.Adapter{Name: "StdApplication real lifecycle and phase hooks", Setup: func(state string) (statetest.Driver, error) {
		evidence := appMatrixEvidence{Trace: []string{}}
		module := &appMatrixModule{testModule: testModule{name: "matrix-module"}, evidence: &evidence}
		app, err := NewApplication(WithLogger(nopLogger{}), WithModules(module))
		if err != nil {
			return statetest.Driver{}, err
		}
		owner := app.(*StdApplication)
		owner.phaseChangeHook = func(_ AppPhase, next AppPhase) { evidence.Trace = append(evidence.Trace, next.String()) }
		if state != "created" {
			if err := app.Init(); err != nil {
				return statetest.Driver{}, err
			}
		}
		if state == "running" || state == "stopped" {
			if err := app.Start(); err != nil {
				return statetest.Driver{}, err
			}
		}
		if state == "stopped" {
			if err := app.Stop(); err != nil {
				return statetest.Driver{}, err
			}
		}
		return statetest.Driver{
			Read: func() (statetest.Snapshot, error) {
				evidence.Cancelled = module.ctx != nil && module.ctx.Err() != nil
				data, err := json.Marshal(evidence)
				return statetest.Snapshot{State: owner.Phase().String(), Evidence: string(data)}, err
			},
			Apply: func(event string) error {
				switch event {
				case "init":
					return app.Init()
				case "start":
					return app.Start()
				default:
					return app.Stop()
				}
			},
			Close: func() error {
				if owner.Phase() == PhaseRunning {
					return app.Stop()
				}
				return nil
			},
		}, nil
	}}
	r, err := statetest.RunMatrix(spec, adapter)
	if err != nil || r.Executed != 3 || r.Excluded != 9 {
		t.Fatalf("normal lifecycle matrix (9 unresolved policy cells excluded): %+v %v", r, err)
	}
}
