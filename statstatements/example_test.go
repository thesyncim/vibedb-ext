package statstatements_test

import (
	"context"
	"fmt"
	"time"

	"github.com/thesyncim/vibedb-ext/statstatements"
)

func ExampleNormalizeSQL() {
	normA, idA := statstatements.NormalizeSQL("SELECT * FROM users WHERE id = 42 AND status IN ('active', 'pending')")
	normB, idB := statstatements.NormalizeSQL("SELECT * FROM users WHERE id = 99 AND status IN ('closed')")
	fmt.Printf("%s\nsameID=%v\n", normA, idA == idB && normA == normB)
	// Output:
	// SELECT * FROM users WHERE id = $1 AND status IN ($2)
	// sameID=true
}

func ExampleRegistry() {
	reg := statstatements.NewRegistry(100)
	reg.RecordQuery("app", "svc", "SELECT id FROM users WHERE id = 1", 2*time.Millisecond, 1, nil)
	reg.RecordQuery("app", "svc", "SELECT id FROM users WHERE id = 2", 4*time.Millisecond, 1, nil)

	stats := reg.Snapshot(statstatements.SnapshotOptions{SortBy: statstatements.SortByCalls, Limit: 1})
	fmt.Printf("calls=%d rows=%d mean_ms=%.1f\n", stats[0].Calls, stats[0].Rows, stats[0].MeanExecTimeNs/1e6)
	// Output:
	// calls=2 rows=2 mean_ms=3.0
}

func ExampleMergeStatements() {
	r1 := statstatements.NewRegistry(64)
	r1.RecordQuery("app", "svc", "SELECT * FROM orders WHERE id = 1", 2*time.Millisecond, 1, nil)
	s1 := r1.Snapshot(statstatements.SnapshotOptions{})
	s1[0].Nodes = []string{"gw-1"}

	r2 := statstatements.NewRegistry(64)
	r2.RecordQuery("app", "svc", "SELECT * FROM orders WHERE id = 2", 6*time.Millisecond, 2, nil)
	s2 := r2.Snapshot(statstatements.SnapshotOptions{})
	s2[0].Nodes = []string{"gw-2"}

	merged := statstatements.MergeStatements([][]statstatements.StatementStat{s1, s2}, statstatements.SnapshotOptions{})
	fmt.Printf("calls=%d rows=%d mean_ms=%.1f nodes=%v\n",
		merged[0].Calls, merged[0].Rows, merged[0].MeanExecTimeNs/1e6, merged[0].Nodes)
	// Output:
	// calls=2 rows=3 mean_ms=4.0 nodes=[gw-1 gw-2]
}

func ExampleActivityTracker() {
	tracker := statstatements.NewActivityTracker("gw-1")
	tracker.Upsert(statstatements.ActivityEntry{
		PID:     101,
		User:    "app",
		State:   "active",
		Query:   "SELECT 1",
		TxAgeMs: 250,
	})
	rows, _ := tracker.ActivitySnapshot(context.Background())
	fmt.Printf("node=%s pid=%d state=%s\n", rows[0].Node, rows[0].PID, rows[0].State)
	// Output:
	// node=gw-1 pid=101 state=active
}
