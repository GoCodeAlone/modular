package database

import (
	"errors"
	"testing"
	"time"

	"github.com/GoCodeAlone/go-db-credential-refresh/driver"
	"github.com/jackc/pgx/v5"
)

func TestCredentialRefreshEncodedPostgresOptions(t *testing.T) {
	const want = "credential refresh +&=% fixture"
	db, opts, err := extractDatabaseAndOptions("postgres://fixture:synthetic@db.invalid:5432/fixture?application_name=credential%20refresh%20%2B%26%3D%25%20fixture&sslmode=require&connect_timeout=10")
	if err != nil {
		t.Fatal("extract options")
	}
	cfg, err := pgx.ParseConfig(driver.PgFormatter("fixture", "synthetic", "db.invalid", 5432, db, opts))
	if err != nil {
		t.Fatal("parse formatted options")
	}
	if cfg.RuntimeParams["application_name"] != want {
		t.Fatal("encoded application_name failed roundtrip")
	}
	if cfg.Database != "fixture" || cfg.Host != "db.invalid" || cfg.Port != 5432 || cfg.User != "fixture" || cfg.Password != "synthetic" ||
		cfg.TLSConfig == nil || cfg.ConnectTimeout != 10*time.Second {
		t.Fatal("connection identity or TLS/timeout option changed")
	}
}

func TestCredentialRefreshURIOptionDecoding(t *testing.T) {
	for _, tc := range []struct{ name, dsn, db, value string }{
		{"raw plus", "postgres://fixture@db.invalid/fixture?application_name=one+two", "fixture", "one+two"},
		{"encoded slash", "postgres://fixture@db.invalid/fixture%2Fdb?application_name=one%2Ftwo", "fixture/db", "one/two"},
		{"no database", "postgres://fixture@db.invalid?application_name=one%20two", "", "one two"},
		{"encoded key", "postgres://fixture@db.invalid/fixture?application%5Fname=one%20two", "fixture", "one two"},
		{"encoded equals and trailing separator", "postgres://fixture@db.invalid/fixture?application_name=one%3Dtwo&", "fixture", "one=two"},
		{"raw edge spaces", "postgres://fixture@db.invalid/fixture?application_name= one+two ", "fixture", "one+two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, opts, err := extractDatabaseAndOptions(tc.dsn)
			if err != nil || db != tc.db || opts["application_name"] != tc.value {
				t.Fatal("URI option decoding mismatch")
			}
		})
	}
	for _, dsn := range []string{"postgres://fixture@db.invalid/fixture?application_name=%zz", "postgres://fixture@db.invalid/fixture?application%zzname=value"} {
		if _, _, err := extractDatabaseAndOptions(dsn); !errors.Is(err, ErrInvalidDSNFormat) {
			t.Fatal("malformed URI escape accepted")
		}
	}
}

func TestCredentialRefreshURIRejectsOwnerOverridesAndMalformedQuery(t *testing.T) {
	const base = "postgres://fixture@db.invalid:5432/fixture?"
	for _, tc := range []struct {
		name, query string
	}{
		{"host", "host=foreign.invalid"},
		{"encoded host", "h%6fst=foreign.invalid"},
		{"case alias", "Host=foreign.invalid"},
		{"hostaddr", "hostaddr=192.0.2.1"},
		{"port", "port=6432"},
		{"user", "user=foreign"},
		{"password", "password=synthetic"},
		{"encoded password", "pass%77ord=synthetic"},
		{"dbname", "dbname=foreign"},
		{"database", "data%62ase=foreign"},
		{"service", "service=foreign"},
		{"servicefile", "servicefile=fixture.conf"},
		{"passfile", "passfile=fixture.conf"},
		{"missing separator", "application_name"},
		{"extra separator", "application_name=one=two"},
		{"empty key", "=value"},
		{"leading separator", "&application_name=one"},
		{"consecutive separator", "application_name=one&&connect_timeout=10"},
		{"nul key", "application%00_name=one"},
		{"nul value", "application_name=one%00two"},
		{"raw interior space", "application_name=one two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := extractDatabaseAndOptions(base + tc.query); !errors.Is(err, ErrInvalidDSNFormat) {
				t.Fatal("unsafe or malformed URI option accepted")
			}
		})
	}
	if _, _, err := extractDatabaseAndOptions("postgres://fixture@db.invalid/fixture%00db"); !errors.Is(err, ErrInvalidDSNFormat) {
		t.Fatal("NUL database name accepted")
	}
}
