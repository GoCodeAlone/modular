package eventbus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/GoCodeAlone/modular"
	"github.com/stretchr/testify/require"
)

// A synchronous callback can block on the module's own mutex. Neither a
// virtual timer nor cancellation can unwind that stack. Bound and reap the
// single test process instead of leaving a blocked goroutine in the suite.
func TestEngineRouterModuleCleanupReentry385(t *testing.T) {
	api := optIn385(t, "module")
	const child = "MODULAR_EVENTBUS_REENTRY385_CHILD"
	const completed = "completed module cleanup reentry #385"
	if os.Getenv(child) != "1" {
		exe, err := os.Executable()
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestEngineRouterModuleCleanupReentry385$", "-test.count=1")
		cmd.Env = []string{child + "=1"}
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		require.NoError(t, ctx.Err(), "module cleanup reentry timed out")
		require.NoError(t, err, "reentry child: %s", out)
		require.Contains(t, string(out), completed, "child must exercise the callback")
		return
	}

	s := &trace385{
		escape: make(chan struct{}), first: make(chan struct{}), proceed: make(chan struct{}),
		startErr: errors.New("C failed after acquisition"),
	}
	defer close(s.escape)
	close(s.proceed)
	bindings, engines := engines385(s)
	for _, e := range engines {
		close(e.allowExit)
	}
	var m *EventBusModule
	bindings[2].cleanup = func(ctx context.Context) error {
		// Reenter synchronously before acknowledging C's release. A nested
		// lifecycle operation must refuse while its caller is unwinding.
		probe, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		deadline, _ := probe.Deadline()
		event := modular.NewCloudEvent("probe.C", "fixture", nil, nil)
		if errors.Is(m.EmitEvent(probe, event), ErrNoSubjectForEventEmission) {
			s.record("no subject")
		}
		for _, call := range []struct {
			name string
			fn   func(context.Context) error
		}{{"start", m.Start}, {"stop", m.Stop}} {
			err := call.fn(probe)
			if errors.Is(err, ErrEngineLifecycleBusy) {
				s.record("refused " + call.name)
			}
		}
		if probe.Err() != nil || !time.Now().Before(deadline) {
			s.record("expired during reentry")
		}
		return engines["C"].cleanup(ctx)
	}
	var err error
	m, err = api.module(bindings)
	require.NoError(t, err)
	require.NotNil(t, m)
	f := &feeder385{source: t.Name(), kind: "custom"}
	app := app385(t, m, f)
	app.RegisterConfigSection(ModuleName, modular.NewStdConfigProvider(f.config()))
	require.NoError(t, m.Init(app))
	s.startAllowed.Store(true)
	require.ErrorIs(t, m.Start(t.Context()), s.startErr)
	require.False(t, m.isStarted.Load())
	current, pending := api.state(m.GetRouter())
	require.Empty(t, current)
	require.Empty(t, pending)
	// Exit gates were open, so worker exit may race the cleanup log.
	require.ElementsMatch(t, []string{
		"acquire A", "ready A", "acquire B", "ready B", "acquire C", "fail C",
		"no subject", "refused start", "refused stop",
		"hook C", "exit C", "released C",
		"stop B", "exit B", "released B",
		"stop A", "exit A", "released A",
	}, s.snapshot())
	fmt.Println(completed)
}
