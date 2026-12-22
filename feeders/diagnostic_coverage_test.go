package feeders

import (
	"fmt"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type coverageLogger struct{ buf strings.Builder }

func (l *coverageLogger) Debug(msg string, args ...any) { fmt.Fprintln(&l.buf, msg, args) }

const coverageSecret = "synthetic-diagnostic-credential"
const coverageKey = "synthetic-dynamic-tenant"

func (l *coverageLogger) verify(t *testing.T) {
	t.Helper()
	require.NotContains(t, l.buf.String(), coverageSecret)
	require.NotContains(t, l.buf.String(), coverageKey)
	require.NotEmpty(t, l.buf.String())
}
func fixture(t *testing.T, name, data string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), coverageKey, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0700))
	require.NoError(t, os.WriteFile(p, []byte(data), 0600))
	return p
}

type diagInner struct {
	Number int `env:"MODULAR_DIAG_N"`
	Plain  string
}
type diagTarget struct {
	Nested          diagInner
	Pointer         *diagInner
	Number          int    `env:"MODULAR_DIAG_N"`
	Missing         string `env:"MODULAR_DIAG_MISSING"`
	Untagged        string
	UntaggedPointer *string
	Value           *int `env:"MODULAR_DIAG_P"`
}

func TestVerboseEnvFailureDiagnostics(t *testing.T) {
	ResetGlobalEnvCatalog()
	defer ResetGlobalEnvCatalog()
	t.Setenv("MODULAR_DIAG_N", coverageSecret)
	t.Setenv("MODULAR_DIAG_P", coverageSecret)
	for _, kind := range []string{"env", "instance", "affixed", "tenant"} {
		t.Run(kind, func(t *testing.T) {
			l := &coverageLogger{}
			switch kind {
			case "env":
				f := NewEnvFeeder()
				f.SetVerboseDebug(true, l)
				_ = f.Feed(&diagTarget{Pointer: &diagInner{}})
				_ = f.Feed(&struct {
					Value *int `env:"MODULAR_DIAG_P"`
				}{})
				_ = f.Feed(&struct {
					Plain   string
					Missing string `env:"MODULAR_DIAG_MISSING"`
					Pointer *string
				}{})
			case "affixed":
				f := NewAffixedEnvFeeder("", "")
				f.SetVerboseDebug(true, l)
				_ = f.Feed(&diagTarget{})
				_ = f.Feed(&struct {
					Missing string `env:"MODULAR_DIAG_MISSING"`
				}{})
			case "instance":
				f := NewInstanceAwareEnvFeeder(nil)
				f.SetVerboseDebug(true, l)
				for _, invalid := range []any{nil, 42, new(int)} {
					require.Error(t, f.FeedKey(coverageKey, invalid))
				}
				_ = f.Feed(&diagTarget{Pointer: &diagInner{}})
				_ = f.FeedKey(coverageKey, &diagTarget{Pointer: &diagInner{}})
				_ = f.FeedKey(coverageKey, &struct {
					Nested  diagInner
					Pointer *diagInner
					Plain   string
				}{Pointer: &diagInner{}})
			case "tenant":
				f := NewTenantAffixedEnvFeeder(func(string) string { return coverageKey + "_" }, func(string) string { return "_" + coverageKey })
				f.SetVerboseDebug(true, l)
				require.NoError(t, f.FeedKey(coverageKey, &struct {
					Missing string `env:"MODULAR_DIAG_MISSING"`
				}{}))
				require.NoError(t, f.Feed(&diagTarget{}))
				require.Error(t, f.FeedKey(coverageKey, 42))
			}
			l.verify(t)
		})
	}
}

func TestVerboseFileFeederDiagnostics(t *testing.T) {
	type target struct {
		Number int `yaml:"number" json:"number" toml:"number"`
	}
	type keyFeeder interface {
		Feed(any) error
		FeedKey(string, any) error
		SetVerboseDebug(bool, interface{ Debug(string, ...any) })
	}
	for _, tc := range []struct {
		name      string
		make      func(string) keyFeeder
		good, bad string
	}{
		{"json", func(p string) keyFeeder { return NewJSONFeeder(p) }, fmt.Sprintf("{%q:{\"number\":3}}", coverageKey), "{" + coverageSecret},
		{"yaml", func(p string) keyFeeder { return NewYamlFeeder(p) }, fmt.Sprintf("%q:\n  number: 3\n", coverageKey), "[" + coverageSecret},
		{"toml", func(p string) keyFeeder { return NewTomlFeeder(p) }, fmt.Sprintf("[%q]\nnumber=3\n", coverageKey), "[" + coverageSecret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &coverageLogger{}
			f := tc.make(fixture(t, "config."+tc.name, tc.good))
			f.SetVerboseDebug(true, l)
			var cfg target
			require.NoError(t, f.FeedKey(coverageKey, &cfg))
			require.Equal(t, 3, cfg.Number)
			bad := tc.make(fixture(t, "broken."+tc.name, tc.bad))
			bad.SetVerboseDebug(true, l)
			require.Error(t, bad.Feed(&cfg))
			require.Error(t, bad.FeedKey(coverageKey, &cfg))
			missing := tc.make(filepath.Join(t.TempDir(), coverageKey))
			missing.SetVerboseDebug(true, l)
			_ = missing.Feed(&cfg)
			_ = missing.FeedKey(coverageKey, &cfg)
			l.verify(t)
		})
	}
}

func TestVerboseDotenvAndBaseDiagnostics(t *testing.T) {
	l := &coverageLogger{}
	ResetGlobalEnvCatalog()
	defer ResetGlobalEnvCatalog()
	for _, tc := range []struct {
		data   string
		target any
	}{
		{coverageSecret, &diagTarget{}},
		{"MODULAR_DIAG_N=" + coverageSecret, &diagTarget{}},
		{"MODULAR_DIAG_N=" + coverageSecret, &struct {
			Number uint `env:"MODULAR_DIAG_N"`
		}{}},
		{"MODULAR_DIAG_N=" + coverageSecret, &struct {
			Number float64 `env:"MODULAR_DIAG_N"`
		}{}},
		{"MODULAR_DIAG_N=" + coverageSecret, &struct {
			Number bool `env:"MODULAR_DIAG_N"`
		}{}},
	} {
		f := NewDotEnvFeeder(fixture(t, ".env", tc.data))
		f.SetVerboseDebug(true, l)
		require.Error(t, f.Feed(tc.target))
	}
	f := NewDotEnvFeeder(filepath.Join(t.TempDir(), coverageKey))
	f.SetVerboseDebug(true, l)
	require.Error(t, f.Feed(&diagTarget{}))
	base := NewBaseConfigFeeder(filepath.Join(t.TempDir(), coverageKey), coverageKey)
	base.SetVerboseDebug(true, l)
	require.NoError(t, base.Feed(&diagTarget{}))
	require.NoError(t, base.FeedKey(coverageKey, &diagTarget{}))
	l.verify(t)
}
