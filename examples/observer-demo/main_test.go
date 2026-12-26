package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/GoCodeAlone/modular"
	cloudevents "github.com/cloudevents/sdk-go/v2"
)

// Only the two Subject methods used by the demo are exercised. Embedding the
// existing Application interface supplies the unrelated application surface.
type demoSubjectFixture struct {
	modular.Application
	registerErr   error
	notifyErr     error
	registrations int
	observer      modular.Observer
	eventTypes    []string
	notifications int
	event         cloudevents.Event
}

var _ modular.Application = (*demoSubjectFixture)(nil)
var _ modular.Subject = (*demoSubjectFixture)(nil)

func (f *demoSubjectFixture) RegisterObserver(observer modular.Observer, eventTypes ...string) error {
	f.registrations++
	f.observer = observer
	f.eventTypes = append([]string(nil), eventTypes...)
	return f.registerErr
}
func (f *demoSubjectFixture) UnregisterObserver(modular.Observer) error { return nil }
func (f *demoSubjectFixture) GetObservers() []modular.ObserverInfo      { return nil }
func (f *demoSubjectFixture) NotifyObservers(_ context.Context, event cloudevents.Event) error {
	f.notifications++
	f.event = event
	return f.notifyErr
}

// Match the existing demonstration's context lookup, without changing the
// framework's context keys or claiming this fixture is real application flow.
type demoSubjectContext struct {
	context.Context
	subject modular.Subject
}

func (ctx demoSubjectContext) Value(key any) any {
	if name, ok := key.(string); ok && name == "app" {
		return ctx.subject
	}
	return ctx.Context.Value(key)
}

func TestDemoModuleRegisterObserverResult(t *testing.T) {
	sentinel := errors.New("synthetic registration failure")
	for _, tc := range []struct {
		name    string
		failure error
	}{{"successful_registration", nil}, {"wrapped_registration_error", sentinel}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &demoSubjectFixture{registerErr: tc.failure}
			err := (&DemoModule{}).Init(f)
			if tc.failure == nil {
				if err != nil {
					t.Fatalf("successful registration returned an error: %v", err)
				}
			} else if !errors.Is(err, tc.failure) {
				t.Fatalf("registration error not preserved: %v", err)
			}
			if f.registrations != 1 || f.observer == nil || f.observer.ObserverID() != "demo-module-observer" || !reflect.DeepEqual(f.eventTypes, []string{"com.modular.application.after.start"}) {
				t.Fatalf("unexpected registration: count=%d observer=%v types=%v", f.registrations, f.observer, f.eventTypes)
			}
		})
	}
	// The existing optional observer contract still permits an application
	// that does not implement Subject.
	t.Run("no_subject", func(t *testing.T) {
		if err := (&DemoModule{}).Init(nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDemoModuleNotifyObserversResult(t *testing.T) {
	sentinel := errors.New("synthetic notification failure")
	started := cloudevents.NewEvent()
	started.SetType("com.modular.application.after.start")
	for _, tc := range []struct {
		name    string
		failure error
	}{{"successful_notification", nil}, {"wrapped_notification_error", sentinel}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &demoSubjectFixture{notifyErr: tc.failure}
			ctx := demoSubjectContext{Context: context.Background(), subject: f}
			err := (&DemoModule{}).handleEvent(ctx, started)
			if tc.failure == nil {
				if err != nil {
					t.Fatalf("successful notification returned an error: %v", err)
				}
			} else if !errors.Is(err, tc.failure) {
				t.Fatalf("notification error not preserved: %v", err)
			}
			if f.notifications != 1 || f.event.Type() != "com.demo.module.message" || f.event.Source() != "demo-module" {
				t.Fatalf("unexpected notification: count=%d type=%q source=%q", f.notifications, f.event.Type(), f.event.Source())
			}
		})
	}
	t.Run("unrelated_event", func(t *testing.T) {
		f := &demoSubjectFixture{}
		event := cloudevents.NewEvent()
		event.SetType("com.demo.unrelated")
		if err := (&DemoModule{}).handleEvent(demoSubjectContext{Context: context.Background(), subject: f}, event); err != nil || f.notifications != 0 {
			t.Fatalf("unrelated event: err=%v notifications=%d", err, f.notifications)
		}
	})
	t.Run("no_subject", func(t *testing.T) {
		if err := (&DemoModule{}).handleEvent(context.Background(), started); err != nil {
			t.Fatal(err)
		}
	})
}
