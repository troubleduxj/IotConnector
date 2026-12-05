package db

import (
	"context"
	"path/filepath"
	"testing"
)

func TestDBReadOnlyPoolAndBatchPoisonPillIsolation(t *testing.T) {
	ctx := context.Background()
	database, err := OpenPath(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("OpenPath: %v", err)
	}
	defer database.Close()

	if database.RO() == nil || database.RO() == database.DB {
		t.Fatalf("expected dedicated read-only pool to be initialized")
	}

	// Read-only pool must reject writes (query_only=ON).
	if _, err := database.RO().ExecContext(ctx, `INSERT INTO kv(key, value) VALUES ('ro_should_fail', '1')`); err == nil {
		t.Fatalf("expected read-only pool to reject INSERT")
	}

	// Batch must isolate a poison-pill SQL statement while committing surrounding valid statements.
	batch := NewBatch(database)
	batch.Exec(`INSERT INTO kv(key, value) VALUES (?, ?)`, "good_1", "v1")
	batch.Exec(`INSERT INTO nonexistent_table_xyz(a) VALUES (?)`, "poison")
	batch.Exec(`INSERT INTO kv(key, value) VALUES (?, ?)`, "good_2", "v2")

	if err := batch.Flush(ctx); err != nil {
		t.Fatalf("Flush should succeed after isolating poison pill, got: %v", err)
	}
	if batch.Isolated() != 1 {
		t.Fatalf("expected Isolated()=1, got %d", batch.Isolated())
	}
	pending, _, _ := batch.Stats()
	if pending != 0 {
		t.Fatalf("expected pending=0 after isolation, got %d", pending)
	}

	var v1, v2 string
	if err := database.RO().QueryRowContext(ctx, `SELECT value FROM kv WHERE key='good_1'`).Scan(&v1); err != nil || v1 != "v1" {
		t.Fatalf("good_1 missing via RO pool: v=%q err=%v", v1, err)
	}
	if err := database.RO().QueryRowContext(ctx, `SELECT value FROM kv WHERE key='good_2'`).Scan(&v2); err != nil || v2 != "v2" {
		t.Fatalf("good_2 missing via RO pool: v=%q err=%v", v2, err)
	}
}
