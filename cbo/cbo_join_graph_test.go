package cbo

import (
	"strings"
	"testing"

	"github.com/thesyncim/vibecodec/vcs1"
	"github.com/thesyncim/vibedb-ext/alloctest"
	"github.com/thesyncim/vibedb-ext/planner"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

func TestPhysicalPlanBuildValidateExplain(t *testing.T) {
	st := buildVCS1TableStats(t, 42, 10000, 1000, 0)
	preds := []CBOPredicate{
		{ColID: 1, Op: CBOPredEq, Kind: vcs1.VCS1KindInt64, Key: vcs1.VCS1OrderKeyInt64(7)},
	}
	caps := CBOStorageCaps{HasBSI1: true, RowBytes: 32, HasOrderBy: true, HasLimit: true, Limit: 10}
	params := DefaultCBOCostParams()

	plan, ok := BuildSingleTablePlan(42, &st, preds, caps, params)
	if !ok {
		t.Fatal("BuildSingleTablePlan returned false")
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	fp := plan.Fingerprint()
	if fp == 0 {
		t.Fatal("expected non-zero fingerprint")
	}
	explain := string(plan.AppendExplainInto(nil))
	if !strings.Contains(explain, "Sort(TopN=10") || !strings.Contains(explain, "BSI1") {
		t.Fatalf("unexpected explain: %s", explain)
	}

	stR := buildVCS1TableStats(t, 43, 200, 200, 0)
	jPlan, ok := BuildTwoWayJoinPlan(42, 43, &st, &stR, preds, nil, caps, CBOStorageCaps{RowBytes: 24}, 1, true, params)
	if !ok {
		t.Fatal("BuildTwoWayJoinPlan returned false")
	}
	if err := jPlan.Validate(); err != nil {
		t.Fatalf("join Validate failed: %v", err)
	}
	if jPlan.Fingerprint() == fp {
		t.Fatal("expected distinct fingerprints")
	}
	jExplain := string(jPlan.AppendExplainInto(nil))
	if !strings.Contains(jExplain, "Join(") {
		t.Fatalf("unexpected join explain: %s", jExplain)
	}

	// Corrupt DAG check
	bad := plan
	bad.Nodes[0].Left = 0
	if err := bad.Validate(); err == nil {
		t.Fatal("expected Validate error on self-cycle")
	}
}

func TestOptimizeSelectJoinsFromVCS1AndSOTA(t *testing.T) {
	stmt, err := sqlast.ParseStatement("SELECT big.k FROM big INNER JOIN mid ON big.k = mid.k INNER JOIN tiny ON mid.k = tiny.k")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	sel := stmt.Select
	if sel == nil {
		t.Fatal("expected SelectStmt")
	}
	// Assign source indices matching FROM order as binding does.
	sel.From[1].On.Keys[0].Left.Source = 0
	sel.From[1].On.Keys[0].Right.Source = 1
	sel.From[2].On.Keys[0].Left.Source = 1
	sel.From[2].On.Keys[0].Right.Source = 2

	stBig := buildVCS1TableStats(t, 1, 100000, 1000, 0)
	stMid := buildVCS1TableStats(t, 2, 5000, 500, 0)
	stTiny := buildVCS1TableStats(t, 3, 50, 50, 0)

	statsMap := map[string]*vcs1.VCS1StatsView{
		"big":  &stBig,
		"mid":  &stMid,
		"tiny": &stTiny,
	}
	colName := func(colID uint32) string {
		if colID == 1 {
			return "k"
		}
		return ""
	}
	colID := func(name string) (uint32, bool) {
		if name == "k" {
			return 1, true
		}
		return 0, false
	}

	var gotJG JoinGraphSOTAInfo
	var gotTables int
	err = OptimizeSelectJoinsFromVCS1(
		sel,
		func(table string) (*vcs1.VCS1StatsView, func(uint32) string, bool, bool) {
			vs, ok := statsMap[table]
			return vs, colName, false, ok
		},
		func(jg JoinGraphSOTAInfo) { gotJG = jg },
		func(resolve func(string) (planner.JoinTableStats, bool, bool)) error {
			for _, tbl := range []string{"big", "mid", "tiny"} {
				jts, _, ok := resolve(tbl)
				if !ok || !jts.Analyzed || jts.RowCount == 0 {
					t.Fatalf("missing stats for %s: %+v ok=%v", tbl, jts, ok)
				}
				gotTables++
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("OptimizeSelectJoinsFromVCS1 failed: %v", err)
	}
	if gotTables != 3 || gotJG.RelationCount != 3 || gotJG.EquiEdgeCount != 2 {
		t.Fatalf("unexpected join graph summary: tables=%d jg=%+v", gotTables, gotJG)
	}

	var sp SOTAStatementPlan
	tableIDs := map[string]uint32{"big": 1, "mid": 2, "tiny": 3}
	resolveSOTA := func(table string) (SOTAJoinTableInput, bool) {
		vs, ok := statsMap[table]
		if !ok {
			return SOTAJoinTableInput{}, false
		}
		return SOTAJoinTableInput{
			TableID: tableIDs[table],
			Stats:   vs,
			ColName: colName,
			ColID:   colID,
		}, true
	}
	if err := sp.PlanFromSelect(sel, resolveSOTA, nil, nil); err != nil {
		t.Fatalf("PlanFromSelect failed: %v", err)
	}
	if !sp.HasJoinGraph || !sp.HasPhysicalPlan {
		t.Fatalf("expected join graph and physical plan, got %+v", sp)
	}
	summary := string(sp.AppendSummaryInto(nil))
	if !strings.Contains(summary, "sota_join_graph rels=3 equi=2") {
		t.Fatalf("unexpected summary: %s", summary)
	}

	var buf [256]byte
	if allocs := alloctest.PerRun(100, func() {
		_ = sp.AppendSummaryInto(buf[:0])
	}); allocs != 0 {
		t.Fatalf("SOTAStatementPlan.AppendSummaryInto allocs = %v, want 0", allocs)
	}
}
