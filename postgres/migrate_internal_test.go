package postgres

import (
	"testing"
)

func TestMigrationConnConfigAcceptsPoolParameters(t *testing.T) {
	tests := []struct {
		name, url string
		wantTLS   bool
	}{
		{name: "plain", url: "postgres://u:p@db.example:5433/billing?sslmode=disable"},
		{name: "pool size", url: "postgres://u:p@db.example:5433/billing?sslmode=disable&pool_max_conns=20"},
		{name: "pool size and idle time", url: "postgres://u:p@db.example:5433/billing?pool_max_conns=20&pool_max_conn_idle_time=30s&sslmode=disable"},
		{name: "every pool parameter", url: "postgres://u:p@db.example:5433/billing?sslmode=disable&pool_max_conns=20&pool_min_conns=1&pool_min_idle_conns=1&pool_max_conn_lifetime=1h&pool_max_conn_idle_time=30s&pool_health_check_period=1m&pool_max_conn_lifetime_jitter=1m"},
		{name: "sslmode kept", url: "postgres://u:p@db.example:5433/billing?pool_max_conns=20&sslmode=require", wantTLS: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cc, err := migrationConnConfig(tt.url)
			if err != nil {
				t.Fatalf("migrationConnConfig: %v", err)
			}
			if cc.Host != "db.example" || cc.Port != 5433 || cc.Database != "billing" || cc.User != "u" || cc.Password != "p" {
				t.Errorf("config = %s@%s:%d/%s", cc.User, cc.Host, cc.Port, cc.Database)
			}
			if got := cc.TLSConfig != nil; got != tt.wantTLS {
				t.Errorf("TLS = %v, want %v", got, tt.wantTLS)
			}
			// What is left here is sent to the server as a session
			// parameter, and the server refuses the ones it does not know.
			for name := range cc.RuntimeParams {
				t.Errorf("%s would be sent to the server as a session parameter", name)
			}
		})
	}
}

func TestMigrationConnConfigKeepsSessionParameters(t *testing.T) {
	cc, err := migrationConnConfig("postgres://u:p@h/db?pool_max_conns=20&application_name=billing&search_path=app")
	if err != nil {
		t.Fatalf("migrationConnConfig: %v", err)
	}
	if cc.RuntimeParams["application_name"] != "billing" || cc.RuntimeParams["search_path"] != "app" || len(cc.RuntimeParams) != 2 {
		t.Fatalf("session parameters = %v", cc.RuntimeParams)
	}
}
