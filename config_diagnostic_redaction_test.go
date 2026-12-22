package modular

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GoCodeAlone/modular/feeders"
)

type diagnosticCapture struct{ lines strings.Builder }

func (l *diagnosticCapture) log(msg string, args ...any)   { fmt.Fprintln(&l.lines, msg, args) }
func (l *diagnosticCapture) Debug(msg string, args ...any) { l.log(msg, args...) }
func (l *diagnosticCapture) Info(msg string, args ...any)  { l.log(msg, args...) }
func (l *diagnosticCapture) Warn(msg string, args ...any)  { l.log(msg, args...) }
func (l *diagnosticCapture) Error(msg string, args ...any) { l.log(msg, args...) }

const diagnosticSecret = "synthetic-no-log-credential"
const diagnosticOpaque = "synthetic-opaque-value"

type diagnosticConfig struct {
	Token   string `env:"MODULAR_DIAG_TOKEN" yaml:"token" json:"token" toml:"token"`
	Display string `env:"MODULAR_DIAG_DISPLAY" yaml:"display" json:"display" toml:"display"`
}

func requireDiagnosticMetadata(t *testing.T, l *diagnosticCapture) {
	t.Helper()
	logs := l.lines.String()
	if strings.Contains(logs, diagnosticSecret) || strings.Contains(logs, diagnosticOpaque) {
		t.Error("configuration diagnostic logged a synthetic raw value")
	}
	if !strings.Contains(logs, "Token") || !strings.Contains(logs, "field") {
		t.Error("configuration diagnostic omitted field metadata")
	}
}

func TestConfigDiagnosticsDoNotLogValues(t *testing.T) {
	feedersAndFixtures := []struct {
		name       string
		makeFeeder func(*testing.T) Feeder
	}{
		{"env", func(t *testing.T) Feeder {
			t.Setenv("MODULAR_DIAG_TOKEN", diagnosticSecret)
			t.Setenv("MODULAR_DIAG_DISPLAY", diagnosticOpaque)
			return feeders.NewEnvFeeder()
		}},
		{"affixed", func(t *testing.T) Feeder {
			t.Setenv("PREFIX_MODULAR_DIAG_TOKEN", diagnosticSecret)
			t.Setenv("PREFIX_MODULAR_DIAG_DISPLAY", diagnosticOpaque)
			return feeders.NewAffixedEnvFeeder("PREFIX_", "")
		}},
		{"instance-aware", func(t *testing.T) Feeder {
			t.Setenv("MODULAR_DIAG_TOKEN", diagnosticSecret)
			t.Setenv("MODULAR_DIAG_DISPLAY", diagnosticOpaque)
			return feeders.NewInstanceAwareEnvFeeder(nil)
		}},
		{"dotenv", func(t *testing.T) Feeder {
			return feeders.NewDotEnvFeeder(writeDiagnosticFixture(t, ".env", "MODULAR_DIAG_TOKEN="+diagnosticSecret+"\nMODULAR_DIAG_DISPLAY="+diagnosticOpaque+"\n"))
		}},
		{"yaml", func(t *testing.T) Feeder {
			return feeders.NewYamlFeeder(writeDiagnosticFixture(t, "config.yaml", "token: "+diagnosticSecret+"\ndisplay: "+diagnosticOpaque+"\n"))
		}},
		{"json", func(t *testing.T) Feeder {
			return feeders.NewJSONFeeder(writeDiagnosticFixture(t, "config.json", fmt.Sprintf("{\"token\":%q,\"display\":%q}", diagnosticSecret, diagnosticOpaque)))
		}},
		{"toml", func(t *testing.T) Feeder {
			return feeders.NewTomlFeeder(writeDiagnosticFixture(t, "config.toml", fmt.Sprintf("token = %q\ndisplay = %q\n", diagnosticSecret, diagnosticOpaque)))
		}},
	}
	for _, tc := range feedersAndFixtures {
		t.Run(tc.name, func(t *testing.T) {
			feeders.ResetGlobalEnvCatalog()
			t.Cleanup(feeders.ResetGlobalEnvCatalog)
			l := &diagnosticCapture{}
			target := &diagnosticConfig{}
			cfg := NewConfig().SetVerboseDebug(true, l)
			cfg.AddFeeder(tc.makeFeeder(t))
			cfg.AddStructKey("config", target)
			if err := cfg.Feed(); err != nil {
				t.Fatal("fixture failed to feed configuration")
			}
			if target.Token != diagnosticSecret || target.Display != diagnosticOpaque {
				t.Fatal("fixture values not populated")
			}
			requireDiagnosticMetadata(t, l)
		})
	}
}

func writeDiagnosticFixture(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigDiagnosticsTrackerAndDiffRetainTrackingNotValues(t *testing.T) {
	l := &diagnosticCapture{}
	tracker := NewDefaultFieldTracker()
	tracker.SetLogger(l)
	tracker.RecordFieldPopulation(FieldPopulation{FieldPath: "Config.Token", FieldName: "Token", FieldType: "string", SourceKey: "TOKEN", Value: diagnosticSecret, FoundKey: "TOKEN"})
	if got := tracker.GetFieldPopulation("Config.Token"); got == nil || got.Value != diagnosticSecret {
		t.Fatal("programmatic tracking value changed")
	}
	d := NewStructStateDiffer(tracker, l)
	d.CaptureBeforeState(&diagnosticConfig{Token: diagnosticOpaque}, "Config")
	d.CaptureAfterStateAndDiff(&diagnosticConfig{Token: diagnosticSecret}, "Config", "fixture", "fixture")
	if strings.Contains(l.lines.String(), diagnosticSecret) || strings.Contains(l.lines.String(), diagnosticOpaque) || !strings.Contains(l.lines.String(), "fieldType") {
		t.Error("tracker diagnostic omitted safe metadata or logged values")
	}
}

func TestConfigDiagnosticsDoNotLogMalformedValues(t *testing.T) {
	type invalidConfig struct {
		Number int `env:"MODULAR_DIAG_INVALID" yaml:"number"`
	}
	for _, kind := range []string{"env", "dotenv", "malformed-dotenv", "yaml"} {
		t.Run(kind, func(t *testing.T) {
			feeders.ResetGlobalEnvCatalog()
			t.Cleanup(feeders.ResetGlobalEnvCatalog)
			l := &diagnosticCapture{}
			cfg := NewConfig().SetVerboseDebug(true, l)
			var f Feeder
			switch kind {
			case "env":
				t.Setenv("MODULAR_DIAG_INVALID", diagnosticSecret)
				f = feeders.NewEnvFeeder()
			case "dotenv":
				f = feeders.NewDotEnvFeeder(writeDiagnosticFixture(t, ".env", "MODULAR_DIAG_INVALID="+diagnosticSecret+"\n"))
			case "malformed-dotenv":
				f = feeders.NewDotEnvFeeder(writeDiagnosticFixture(t, ".env", diagnosticSecret+"\n"))
			case "yaml":
				f = feeders.NewYamlFeeder(writeDiagnosticFixture(t, "config.yaml", "number: "+diagnosticSecret+"\n"))
			}
			cfg.AddFeeder(f)
			cfg.AddStructKey("config", &invalidConfig{})
			err := cfg.Feed()
			if err == nil {
				t.Fatal("malformed input accepted")
			}
			if strings.Contains(l.lines.String(), diagnosticSecret) {
				t.Error("malformed configuration value logged")
			}
			if kind != "yaml" && strings.Contains(err.Error(), diagnosticSecret) {
				t.Error("malformed env value returned in diagnostic error")
			}
		})
	}
}

// Explicitly exercise credential-bearing field metadata, including a pointer
// and arbitrary names that cannot be recognized by a secret-name heuristic.
func TestConfigDiagnosticsCredentialFields(t *testing.T) {
	l := &diagnosticCapture{}
	tracker := NewDefaultFieldTracker()
	tracker.SetLogger(l)
	for _, name := range []string{"JWTSigningKey", "OAuthClientSecret", "DatabaseDSN", "RedisPassword", "CloudAccessKey", "BrokerURL", "Display"} {
		tracker.RecordFieldPopulation(FieldPopulation{FieldPath: "Credential." + name, FieldName: name, FieldType: "string", Value: diagnosticSecret, FoundKey: name})
		if !strings.Contains(l.lines.String(), "fieldType") {
			t.Error("structural field type omitted")
		}
	}
	t.Setenv("MODULAR_DIAG_POINTER", diagnosticSecret)
	feeders.ResetGlobalEnvCatalog()
	t.Cleanup(feeders.ResetGlobalEnvCatalog)
	target := struct {
		Token *string `env:"MODULAR_DIAG_POINTER"`
	}{}
	cfg := NewConfig().SetVerboseDebug(true, l)
	cfg.AddFeeder(feeders.NewEnvFeeder())
	cfg.AddStructKey("config", &target)
	if err := cfg.Feed(); err != nil || target.Token == nil || *target.Token != diagnosticSecret {
		t.Fatal("pointer configuration was not applied")
	}
	if strings.Contains(l.lines.String(), diagnosticSecret) {
		t.Error("pointer or credential field value logged")
	}
}

func TestConfigDiagnosticsDoNotLogDynamicMapKeys(t *testing.T) {
	type entry struct {
		Token string `yaml:"token" json:"token" toml:"token"`
	}
	type config struct {
		Connections map[string]entry `yaml:"connections" json:"connections" toml:"connections"`
	}
	keys := []string{"https://fixture-user:synthetic-dynamic-secret@example.invalid/path", "synthetic-dynamic-opaque-key"}
	for _, key := range keys {
		for _, kind := range []string{"yaml", "json", "toml"} {
			t.Run(kind, func(t *testing.T) {
				var feeder Feeder
				switch kind {
				case "yaml":
					feeder = feeders.NewYamlFeeder(writeDiagnosticFixture(t, "config.yaml", fmt.Sprintf("connections:\n  %q:\n    token: %q\n", key, diagnosticSecret)))
				case "json":
					feeder = feeders.NewJSONFeeder(writeDiagnosticFixture(t, "config.json", fmt.Sprintf("{\"connections\":{%q:{\"token\":%q}}}", key, diagnosticSecret)))
				case "toml":
					feeder = feeders.NewTomlFeeder(writeDiagnosticFixture(t, "config.toml", fmt.Sprintf("[connections.%q]\ntoken = %q\n", key, diagnosticSecret)))
				}
				l := &diagnosticCapture{}
				tracker := NewDefaultFieldTracker()
				tracker.SetLogger(l)
				cfg := NewConfig().SetVerboseDebug(true, l)
				cfg.SetFieldTracker(tracker)
				cfg.AddFeeder(feeder)
				target := &config{}
				cfg.AddStructKey("cfg", target)
				if err := cfg.Feed(); err != nil || target.Connections[key].Token != diagnosticSecret {
					t.Fatal("map config failed")
				}
				differ := NewStructStateDiffer(tracker, l)
				differ.CaptureBeforeState(&config{}, "cfg")
				differ.CaptureAfterStateAndDiff(target, "cfg", "fixture", "fixture")
				var tracked bool
				for _, fp := range tracker.FieldPopulations {
					if value, ok := fp.Value.(string); ok && strings.Contains(fp.FieldPath, key) && value == diagnosticSecret {
						tracked = true
					}
				}
				if !tracked {
					t.Error("programmatic dynamic path/value not preserved")
				}
				if strings.Contains(l.lines.String(), key) || strings.Contains(l.lines.String(), diagnosticSecret) {
					t.Error("dynamic map key or value leaked to config logs")
				}
				if !strings.Contains(l.lines.String(), "fieldType") {
					t.Error("structural diagnostics lost")
				}
			})
		}
	}
}

func TestConfigDiagnosticsCatalogMalformedLine(t *testing.T) {
	path := writeDiagnosticFixture(t, ".env", diagnosticSecret+"\n")
	err := feeders.NewEnvCatalog().LoadFromDotEnv(path)
	if err == nil || !errors.Is(err, feeders.ErrDotEnvInvalidLineFormat) {
		t.Fatal("malformed catalog line accepted or error category lost")
	}
	if strings.Contains(err.Error(), diagnosticSecret) {
		t.Error("catalog error disclosed source text")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Error("catalog error lost line number")
	}
}

// A pasted credential with trailing '=' is syntactically a dotenv key with an
// empty value. Parsing still follows the existing rules but must not log it.
func TestConfigDiagnosticsDotenvParsedKey(t *testing.T) {
	feeders.ResetGlobalEnvCatalog()
	t.Cleanup(feeders.ResetGlobalEnvCatalog)
	l := &diagnosticCapture{}
	f := feeders.NewDotEnvFeeder(writeDiagnosticFixture(t, ".env", diagnosticSecret+"=\n"))
	cfg := NewConfig().SetVerboseDebug(true, l)
	cfg.AddFeeder(f)
	cfg.AddStructKey("cfg", &diagnosticConfig{})
	if err := cfg.Feed(); err != nil {
		t.Fatal("fixture failed to parse")
	}
	if strings.Contains(l.lines.String(), diagnosticSecret) {
		t.Error("dotenv raw parsed key leaked")
	}
	if !strings.Contains(l.lines.String(), "lineNum") {
		t.Error("dotenv line metadata omitted")
	}
}

type diagnosticSetup struct {
	Token       string
	setupErr    error
	validateErr error
}

func (d *diagnosticSetup) Setup() error    { return d.setupErr }
func (d *diagnosticSetup) Validate() error { return d.validateErr }

type diagnosticFailFeeder struct{ err error }

func (d diagnosticFailFeeder) Feed(any) error { return d.err }

type diagnosticModuleFeeder struct{ diagnosticFailFeeder }

func (d diagnosticModuleFeeder) FeedWithModuleContext(any, string) error { return d.err }

type diagnosticComplexFeeder struct{ diagnosticFailFeeder }

func (d diagnosticComplexFeeder) FeedKey(string, any) error { return d.err }

func TestConfigDiagnosticControlFlowErrors(t *testing.T) {
	secretErr := errors.New(diagnosticSecret)
	for _, tc := range []struct {
		name    string
		f       Feeder
		target  *diagnosticSetup
		wantErr bool
	}{
		{"module-feeder", diagnosticModuleFeeder{diagnosticFailFeeder{secretErr}}, &diagnosticSetup{}, true},
		{"regular-feeder", diagnosticFailFeeder{secretErr}, &diagnosticSetup{}, true},
		{"complex-feeder", diagnosticComplexFeeder{diagnosticFailFeeder{secretErr}}, &diagnosticSetup{}, true},
		{"validation", diagnosticModuleFeeder{}, &diagnosticSetup{validateErr: secretErr}, true},
		{"setup", diagnosticModuleFeeder{}, &diagnosticSetup{setupErr: secretErr}, true},
		{"success", diagnosticModuleFeeder{}, &diagnosticSetup{}, false},
	} {
		for _, moduleAware := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/module=%t", tc.name, moduleAware), func(t *testing.T) {
				l := &diagnosticCapture{}
				c := NewConfig().SetVerboseDebug(true, l).AddFeeder(tc.f)
				var err error
				if moduleAware {
					err = c.FeedWithModuleContext(tc.target, diagnosticOpaque)
				} else {
					c.AddStructKey(diagnosticOpaque, tc.target)
					err = c.Feed()
				}
				if tc.wantErr != (err != nil) {
					t.Fatalf("unexpected outcome: %v", err)
				}
				if strings.Contains(l.lines.String(), diagnosticSecret) || strings.Contains(l.lines.String(), diagnosticOpaque) {
					t.Fatal("sensitive diagnostics leaked")
				}
				if l.lines.Len() == 0 {
					t.Fatal("no diagnostic metadata")
				}
			})
		}
	}
}
