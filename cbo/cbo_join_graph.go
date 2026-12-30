package cbo

import (
	"strconv"

	"github.com/thesyncim/vibecodec/vcs1"
	"github.com/thesyncim/vibedb-ext/planner"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

// OptimizeSelectJoinsFromVCS1 drives a caller-supplied join-order hook directly
// from verified VCS1 sidecar statistics. colName resolves a column ID to its
// SQL column name (may be nil when only table row counts are needed).
func OptimizeSelectJoinsFromVCS1(
	tree *sqlast.SelectStmt,
	resolve func(table string) (stats *vcs1.VCS1StatsView, colName func(colID uint32) string, preFiltered bool, ok bool),
	onJoinGraph func(JoinGraphSOTAInfo),
	optimizeJoins func(resolve func(table string) (planner.JoinTableStats, bool, bool)) error,
) error {
	if resolve == nil || optimizeJoins == nil {
		return nil
	}
	if onJoinGraph != nil {
		if jg, ok := AnalyzeSelectJoinGraph(tree, nil); ok {
			onJoinGraph(jg)
		}
	}
	return optimizeJoins(func(table string) (planner.JoinTableStats, bool, bool) {
		vs, colName, preFiltered, ok := resolve(table)
		if !ok || vs == nil || !vs.Verified || vs.RowCount == 0 {
			return planner.JoinTableStats{}, false, false
		}
		jts := planner.JoinTableStats{
			RowCount: vs.RowCount,
			Analyzed: true,
		}
		if colName != nil && vs.ColCount > 0 {
			jts.Columns = AppendVCS1JoinColumns(make([]planner.JoinColumnStats, 0, vs.ColCount), vs, colName)
		}
		return jts, preFiltered, true
	})
}

// AppendVCS1JoinColumns appends planner join-column statistics derived from a
// verified VCS1 table view into cols and returns the extended slice.
func AppendVCS1JoinColumns(
	cols []planner.JoinColumnStats,
	vs *vcs1.VCS1StatsView,
	colName func(colID uint32) string,
) []planner.JoinColumnStats {
	for i := range vs.ColCount {
		cv := vs.ColumnAt(i)
		name := colName(cv.ColID)
		if name == "" {
			continue
		}
		cols = append(cols, planner.JoinColumnStats{
			Name:             name,
			NullCount:        cv.NullCount,
			NonNullCount:     cv.NonNullCount,
			DistinctEstimate: cv.NDV,
		})
	}
	return cols
}

// JoinGraphSOTAInfo summarizes S1 join-graph structural properties used to
// gate PredicateTransfer semi-join filtering and cyclic FreeJoin WCOJ plans.
// Strictly pointer-free and stack-allocatable.
type JoinGraphSOTAInfo = planner.JoinGraphSOTAInfo

// AnalyzeJoinGraphSOTA inspects an equijoin graph with zero heap allocations
// using fixed stack union-find arrays, detecting cycles, variable equivalence
// classes, PredicateTransfer eligibility, and cyclic FreeJoin WCOJ eligibility.
func AnalyzeJoinGraphSOTA(edges []CBOJoinEdge, relCount int) JoinGraphSOTAInfo {
	var descBuf [32]planner.JoinGraphEdgeDesc
	var desc []planner.JoinGraphEdgeDesc
	if len(edges) <= len(descBuf) {
		desc = descBuf[:len(edges)]
	} else {
		desc = make([]planner.JoinGraphEdgeDesc, len(edges))
	}
	for i, e := range edges {
		desc[i] = planner.JoinGraphEdgeDesc{
			Left:       e.Left,
			Right:      e.Right,
			LeftColID:  e.LeftColID,
			RightColID: e.RightColID,
			EquiJoin:   e.EquiJoin,
		}
	}
	return planner.AnalyzeJoinGraphSOTA(desc, relCount)
}

// SOTAJoinTableInput supplies S2 statistics, optional BSI1/Roaring bitmaps,
// local predicates, and column-name/ID resolvers for one table entering
// SOTAStatementPlan.PlanFromSelect.
type SOTAJoinTableInput struct {
	TableID     uint32
	Stats       *vcs1.VCS1StatsView
	BSI         *BSITableIndex
	Preds       []CBOPredicate
	PredStrings []string
	Caps        CBOStorageCaps
	ColName     func(colID uint32) string
	ColID       func(name string) (uint32, bool)
	PreFiltered bool
}

// SOTAStatementPlan retains the latest S1/S2 planning summary and reusable
// scratch for a prepared statement so warm re-planning performs 0 B/0 allocs.
type SOTAStatementPlan struct {
	HasJoinGraph  bool
	JoinGraph     JoinGraphSOTAInfo
	HasExactCard  bool
	MaxSkewFactor float64
	ShortCircuit  bool
	Estimates     [MaxCBODPRelations]BSICardEstimate
	EstimateCount int

	HasGroupByRewrite   bool
	GroupByTableID      uint32
	GroupByReducedCount int
	GroupByKeys         [sotaMaxFDNodes]uint32
	GroupByKeyCount     int
	GroupByDropped      [sotaMaxFDNodes]DependentCarry
	GroupByDroppedCount int

	HasPhysicalPlan bool
	PhysicalPlan    PhysicalPlan

	scratch     SOTACBOScratch
	colStatsBuf [MaxCBODPRelations][32]planner.JoinColumnStats
}

// FNV32String hashes s using FNV-1a 32-bit without allocating.
func FNV32String(s string) uint32 {
	const (
		offset32 = 2166136261
		prime32  = 16777619
	)
	h := uint32(offset32)
	for i := range len(s) {
		h ^= uint32(s[i])
		h *= prime32
	}
	return h
}

// PathColumnKey returns the bare column name of a single-segment non-indexed PathExpr.
func PathColumnKey(p *sqlast.PathExpr) (string, bool) {
	if p == nil || len(p.Segments) != 1 || p.Segments[0].IsIndex {
		return "", false
	}
	return p.Segments[0].Key, true
}

// CollectSelectEquiEdges extracts inner equijoin edges from tree.From[0:maxRel]
// into dst without allocating and returns the number of edges written.
func CollectSelectEquiEdges(
	dst []CBOJoinEdge,
	tree *sqlast.SelectStmt,
	maxRel int,
	resolveColID func(fromIdx int, col string) uint32,
) int {
	if tree == nil {
		return 0
	}
	if maxRel > len(tree.From) {
		maxRel = len(tree.From)
	}
	eLen := 0
	for i := 1; i < maxRel; i++ {
		ref := &tree.From[i]
		if ref.Join != sqlast.JoinInner || ref.On == nil || len(ref.On.Keys) == 0 {
			continue
		}
		for _, k := range ref.On.Keys {
			if k.Left == nil || k.Right == nil || eLen >= len(dst) {
				continue
			}
			lSrc, rSrc := k.Left.Source, k.Right.Source
			if lSrc < 0 || lSrc >= maxRel || rSrc < 0 || rSrc >= maxRel || lSrc == rSrc {
				continue
			}
			var lCol, rCol uint32
			if name, ok := PathColumnKey(k.Left); ok {
				if resolveColID != nil {
					lCol = resolveColID(lSrc, name)
				} else {
					lCol = FNV32String(name)
				}
			}
			if name, ok := PathColumnKey(k.Right); ok {
				if resolveColID != nil {
					rCol = resolveColID(rSrc, name)
				} else {
					rCol = FNV32String(name)
				}
			}
			dst[eLen] = CBOJoinEdge{
				Left:       uint8(lSrc),
				Right:      uint8(rSrc),
				LeftColID:  lCol,
				RightColID: rCol,
				EquiJoin:   true,
			}
			eLen++
		}
	}
	return eLen
}

// AnalyzeSelectJoinGraph inspects the equijoin graph of tree with zero heap allocations.
func AnalyzeSelectJoinGraph(
	tree *sqlast.SelectStmt,
	resolveColID func(fromIdx int, col string) uint32,
) (JoinGraphSOTAInfo, bool) {
	if tree == nil || len(tree.From) < 2 {
		return JoinGraphSOTAInfo{}, false
	}
	n := len(tree.From)
	if n > 32 {
		return JoinGraphSOTAInfo{}, false
	}
	var edgeBuf [32]CBOJoinEdge
	eLen := CollectSelectEquiEdges(edgeBuf[:], tree, n, resolveColID)
	if eLen == 0 {
		return JoinGraphSOTAInfo{RelationCount: uint8(n), ConnectedComponents: uint8(n)}, true
	}
	return AnalyzeJoinGraphSOTA(edgeBuf[:eLen], n), true
}

// PlanFromSelect wires S2 (FDGraph GROUP BY reduction + BSI1 exact
// multi-predicate cardinality) and S1 (PredicateTransfer & cyclic FreeJoin WCOJ
// eligibility detection) directly into join planning with zero heap allocations
// on warm re-planning.
func (sp *SOTAStatementPlan) PlanFromSelect(
	tree *sqlast.SelectStmt,
	resolve func(table string) (SOTAJoinTableInput, bool),
	fd *FDGraph,
	optimizeJoins func(resolve func(table string) (planner.JoinTableStats, bool, bool)) error,
) error {
	if sp == nil || resolve == nil {
		return nil
	}
	sp.HasJoinGraph = false
	sp.HasExactCard = false
	sp.MaxSkewFactor = 0
	sp.ShortCircuit = false
	sp.EstimateCount = 0
	sp.HasGroupByRewrite = false
	sp.GroupByTableID = 0
	sp.GroupByReducedCount = 0
	sp.GroupByKeyCount = 0
	sp.GroupByDroppedCount = 0
	sp.HasPhysicalPlan = false

	// S2: FDGraph GROUP BY reduction on single-table base queries.
	if fd != nil && tree != nil && len(tree.GroupBy) > 0 && len(tree.From) >= 1 {
		var (
			gbKeys [sotaMaxFDNodes]uint32
			gbLen  int
			gbSrc  = -1
			gbOK   = true
			tblIn  SOTAJoinTableInput
		)
		for _, p := range tree.GroupBy {
			if p == nil || p.Source < 0 || p.Source >= len(tree.From) || tree.From[p.Source].Kind != sqlast.RelationTable {
				gbOK = false
				break
			}
			if gbSrc < 0 {
				gbSrc = p.Source
				var ok bool
				tblIn, ok = resolve(tree.From[gbSrc].Name)
				if !ok || tblIn.ColID == nil {
					gbOK = false
					break
				}
			} else if p.Source != gbSrc {
				gbOK = false
				break
			}
			colName, ok := PathColumnKey(p)
			if !ok {
				gbOK = false
				break
			}
			colID, ok := tblIn.ColID(colName)
			if !ok || gbLen >= len(gbKeys) {
				gbOK = false
				break
			}
			gbKeys[gbLen] = colID
			gbLen++
		}
		if gbOK && gbLen > 0 {
			res := fd.RewriteGroupBy(tblIn.TableID, gbKeys[:gbLen], &sp.scratch)
			sp.HasGroupByRewrite = true
			sp.GroupByTableID = tblIn.TableID
			sp.GroupByReducedCount = res.ReducedCount
			sp.GroupByKeyCount = min(len(res.Keys), len(sp.GroupByKeys))
			copy(sp.GroupByKeys[:sp.GroupByKeyCount], res.Keys[:sp.GroupByKeyCount])
			sp.GroupByDroppedCount = min(len(res.Dropped), len(sp.GroupByDropped))
			copy(sp.GroupByDropped[:sp.GroupByDroppedCount], res.Dropped[:sp.GroupByDroppedCount])
		}
	}

	// S1: Analyze join graph for PredicateTransfer and cyclic FreeJoin WCOJ eligibility.
	var relInputs [MaxCBODPRelations]SOTAJoinTableInput
	var relHas [MaxCBODPRelations]bool
	var relCount int
	if tree != nil {
		relCount = min(len(tree.From), MaxCBODPRelations)
		for i := range relCount {
			if tree.From[i].Kind == sqlast.RelationTable {
				relInputs[i], relHas[i] = resolve(tree.From[i].Name)
			}
		}
	}
	resolveColID := func(fromIdx int, col string) uint32 {
		if fromIdx >= 0 && fromIdx < relCount && relHas[fromIdx] && relInputs[fromIdx].ColID != nil {
			if id, ok := relInputs[fromIdx].ColID(col); ok {
				return id
			}
		}
		return FNV32String(col)
	}
	if jg, ok := AnalyzeSelectJoinGraph(tree, resolveColID); ok {
		sp.HasJoinGraph = true
		sp.JoinGraph = jg
	}

	// S2: Compute exact BSI1/Roaring multi-predicate cardinalities once per base table.
	var (
		exactCardRows [MaxCBODPRelations]uint64
		hasExactFor   [MaxCBODPRelations]bool
	)
	for i := range relCount {
		in := relInputs[i]
		if !relHas[i] || in.BSI == nil || len(in.Preds) == 0 {
			continue
		}
		est, ok := in.BSI.EstimateExactCardinality(in.Stats, in.Preds, in.PredStrings, &sp.scratch)
		if !ok {
			continue
		}
		sp.HasExactCard = true
		sp.Estimates[i] = est
		if i+1 > sp.EstimateCount {
			sp.EstimateCount = i + 1
		}
		if est.SkewFactor > sp.MaxSkewFactor {
			sp.MaxSkewFactor = est.SkewFactor
		}
		if est.Empty {
			sp.ShortCircuit = true
		}
		exactCardRows[i] = est.ExactRows
		hasExactFor[i] = true
	}

	// Build physical DPsub plan when all FROM entries are physical tables in DP range.
	if tree != nil && relCount >= 2 && len(tree.From) <= MaxCBODPRelations && sp.HasJoinGraph && sp.JoinGraph.EquiEdgeCount > 0 {
		var relsBuf [MaxCBODPRelations]CBOMultiWayRelation
		var edgesBuf [32]CBOJoinEdge
		var predStrBuf [MaxCBODPRelations][]string
		var bsiBuf [MaxCBODPRelations]BSITableIndex
		bsiLen := 0
		allTables := true
		for i := range relCount {
			if tree.From[i].Kind != sqlast.RelationTable || !relHas[i] {
				allTables = false
				break
			}
			in := relInputs[i]
			relsBuf[i] = CBOMultiWayRelation{
				TableID: in.TableID,
				Stats:   in.Stats,
				Preds:   in.Preds,
				Caps:    in.Caps,
			}
			predStrBuf[i] = in.PredStrings
			if in.BSI != nil {
				dup := false
				for bi := range bsiLen {
					if bsiBuf[bi].TableID == in.BSI.TableID {
						dup = true
						break
					}
				}
				if !dup {
					bsiBuf[bsiLen] = *in.BSI
					bsiLen++
				}
			}
		}
		if allTables {
			eLen := CollectSelectEquiEdges(edgesBuf[:], tree, relCount, resolveColID)
			if eLen > 0 {
				res := OptimizeJoinOrderSOTA(
					CBOJoinOrderInput{
						Relations: relsBuf[:relCount],
						Edges:     edgesBuf[:eLen],
						Params:    DefaultCBOCostParams(),
					},
					bsiBuf[:bsiLen],
					predStrBuf[:relCount],
					JoinTypeInner,
					nil,
					0,
					nil,
					fd,
					&sp.scratch,
				)
				if res.OK {
					sp.HasPhysicalPlan = true
					sp.PhysicalPlan = res.Plan
				}
			}
		}
	}

	if optimizeJoins == nil {
		return nil
	}

	// Feed exact BSI1 cardinalities (avoiding double-filtering) into caller hook.
	colSlot := 0
	return optimizeJoins(func(table string) (planner.JoinTableStats, bool, bool) {
		in, ok := resolve(table)
		if !ok || in.Stats == nil || !in.Stats.Verified || in.Stats.RowCount == 0 {
			return planner.JoinTableStats{}, false, false
		}
		rowCount := in.Stats.RowCount
		preFiltered := in.PreFiltered
		for i := range relCount {
			if relHas[i] && tree.From[i].Name == table && hasExactFor[i] {
				rowCount = exactCardRows[i]
				preFiltered = true
				break
			}
		}
		jts := planner.JoinTableStats{
			RowCount: rowCount,
			Analyzed: true,
		}
		if in.ColName != nil && in.Stats.ColCount > 0 {
			var cols []planner.JoinColumnStats
			if colSlot < len(sp.colStatsBuf) && in.Stats.ColCount <= len(sp.colStatsBuf[colSlot]) {
				cols = sp.colStatsBuf[colSlot][:0]
				colSlot++
			} else {
				cols = make([]planner.JoinColumnStats, 0, in.Stats.ColCount)
			}
			jts.Columns = AppendVCS1JoinColumns(cols, in.Stats, in.ColName)
		}
		return jts, preFiltered, true
	})
}

// AppendSummaryInto formats the latest S1/S2 planning decisions into dst with
// zero heap allocations warm.
func (sp *SOTAStatementPlan) AppendSummaryInto(dst []byte) []byte {
	if sp == nil {
		return dst
	}
	if sp.HasGroupByRewrite {
		dst = append(dst, "sota_fd_groupby_reduced="...)
		dst = strconv.AppendInt(dst, int64(sp.GroupByReducedCount), 10)
		dst = append(dst, " sota_fd_keys="...)
		dst = strconv.AppendInt(dst, int64(sp.GroupByKeyCount), 10)
		dst = append(dst, '\n')
	}
	if sp.HasExactCard {
		dst = append(dst, "sota_bsi_exact=1 max_skew="...)
		dst = strconv.AppendFloat(dst, sp.MaxSkewFactor, 'f', 2, 64)
		dst = append(dst, " empty="...)
		if sp.ShortCircuit {
			dst = append(dst, '1')
		} else {
			dst = append(dst, '0')
		}
		dst = append(dst, '\n')
	}
	if sp.HasJoinGraph {
		jg := sp.JoinGraph
		dst = append(dst, "sota_join_graph rels="...)
		dst = strconv.AppendUint(dst, uint64(jg.RelationCount), 10)
		dst = append(dst, " equi="...)
		dst = strconv.AppendUint(dst, uint64(jg.EquiEdgeCount), 10)
		dst = append(dst, " vars="...)
		dst = strconv.AppendUint(dst, uint64(jg.DistinctVarClasses), 10)
		dst = append(dst, " cycle="...)
		if jg.HasCycle {
			dst = append(dst, '1')
		} else {
			dst = append(dst, '0')
		}
		dst = append(dst, " pt="...)
		if jg.UsePredicateTransfer {
			dst = append(dst, '1')
		} else {
			dst = append(dst, '0')
		}
		dst = append(dst, " wcoj="...)
		if jg.UseFreeJoinWCOJ {
			dst = append(dst, '1')
		} else {
			dst = append(dst, '0')
		}
		dst = append(dst, '\n')
	}
	return dst
}
