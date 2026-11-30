package database

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/chengamki-tech/gateroute/v3/internal/database/model"
)

// A panel that already ran Slice 1 has exits/gateways tables without the bridge-job columns.
func TestGatewayJobColumnsAreAddedToExistingTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-ui.db")
	legacy, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"CREATE TABLE gateways (id INTEGER PRIMARY KEY, country TEXT, label TEXT, sources TEXT DEFAULT 'both', target_exits INTEGER DEFAULT 4, enable NUMERIC DEFAULT true, status TEXT DEFAULT 'creating', created_at INTEGER, updated_at INTEGER)",
		"CREATE TABLE exits (id INTEGER PRIMARY KEY, gateway_id INTEGER, exit_id TEXT, kind TEXT, status TEXT DEFAULT 'probing', miss_streak INTEGER DEFAULT 0, created_at INTEGER, updated_at INTEGER)",
		"INSERT INTO gateways (id, country, status) VALUES (1, 'US', 'active')",
		"INSERT INTO exits (id, gateway_id, exit_id, kind, status) VALUES (1, 1, 'us-tx-houston-01', 'socks5', 'active')",
	} {
		if err := legacy.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}
	handle, err := legacy.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := InitDB(path); err != nil {
		t.Fatalf("InitDB over the old schema: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })

	var exit model.Exit
	if err := db.Where("exit_id = ?", "us-tx-houston-01").First(&exit).Error; err != nil {
		t.Fatalf("load the migrated exit: %v", err)
	}
	if exit.Status != "active" || exit.JobId != "" || exit.JobKind != "" || exit.JobError != "" ||
		exit.RelayHost != "" || exit.RelayPort != 0 {
		t.Errorf("migrated exit = %+v, want the old row kept with no pending or failed job", exit)
	}
	var pending int64
	if err := db.Model(&model.Exit{}).Where("job_id <> ?", "").Count(&pending).Error; err != nil || pending != 0 {
		t.Errorf("exits with a pending job = %d (%v), want none: NULL must not count as pending", pending, err)
	}
	var gateway model.Gateway
	if err := db.Where("country = ?", "US").First(&gateway).Error; err != nil {
		t.Fatalf("load the migrated gateway: %v", err)
	}
	if gateway.Status != "active" || gateway.JobError != "" {
		t.Errorf("migrated gateway = %+v, want the old row kept with no recorded failure", gateway)
	}
}

func TestSubBalancerIncludeGatewaysColumnIsAddedToExistingTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-ui.db")
	legacy, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"CREATE TABLE sub_balancers (id INTEGER PRIMARY KEY, remark TEXT, strategy TEXT, inbound_ids TEXT, member_weights TEXT, sort_order INTEGER, enabled NUMERIC, created_at INTEGER, updated_at INTEGER)",
		"INSERT INTO sub_balancers (id, remark, strategy, inbound_ids, sort_order, enabled) VALUES (1, 'agg', 'random', '[1]', 1, 1)",
	} {
		if err := legacy.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}
	handle, err := legacy.DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = handle.Close()
	if err := InitDB(path); err != nil {
		t.Fatalf("InitDB over legacy sub_balancers: %v", err)
	}
	t.Cleanup(func() { _ = CloseDB() })

	var bal model.SubBalancer
	if err := db.First(&bal, 1).Error; err != nil {
		t.Fatalf("load migrated sub_balancer: %v", err)
	}
	if bal.Remark != "agg" || bal.IncludeGateways {
		t.Errorf("migrated sub_balancer = %+v, want IncludeGateways=false", bal)
	}
}
