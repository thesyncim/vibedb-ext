package ext

import (
	"sync/atomic"
	"time"
)

const nsPerMS = 1e6

// StatSnapshotOptions controls sorting and filtering of pg_stat_statements snapshots.
type StatSnapshotOptions struct {
	SortBy   string
	Limit    int
	DBName   string
	UserName string
}

// StatStatementEntry is a normalized statement record returned by a host
// StatStatementsProvider before nanosecond-to-millisecond conversion.
type StatStatementEntry struct {
	QueryID          uint64
	DBName           string
	UserName         string
	NormalizedQuery  string
	Calls            uint64
	Errors           uint64
	TotalExecTimeNs  uint64
	MinExecTimeNs    uint64
	MaxExecTimeNs    uint64
	MeanExecTimeNs   float64
	StdDevExecTimeNs float64
	Rows             int64
	SharedBlksHit    int64
	SharedBlksRead   int64
	TempBlksWritten  int64
	LastSeenAt       time.Time
}

// StatStatementsProvider supplies live statement execution statistics to the
// pg_stat_statements extension. Hosts implement this interface to bind their
// own registry (for example, an embedded driver or cluster gateway registry).
type StatStatementsProvider interface {
	Snapshot(opts StatSnapshotOptions) []StatStatementEntry
	Reset()
}

// StatStatementsFactory lazily constructs a default StatStatementsProvider
// when CREATE EXTENSION pg_stat_statements runs on a Manager with no provider
// already bound.
type StatStatementsFactory func() StatStatementsProvider

var statStatementsFactoryHook atomic.Pointer[StatStatementsFactory]

// SetStatStatementsFactory registers an optional process-wide factory used
// when CREATE EXTENSION pg_stat_statements runs on a Manager with no provider
// bound. Passing nil clears the factory.
func SetStatStatementsFactory(fn StatStatementsFactory) {
	if fn == nil {
		statStatementsFactoryHook.Store(nil)
		return
	}
	statStatementsFactoryHook.Store(&fn)
}

// StatStatementRow mirrors PostgreSQL's pg_stat_statements view schema,
// converting internal nanosecond timings into milliseconds (float64) just like
// PostgreSQL 13+ pg_stat_statements.
type StatStatementRow struct {
	QueryID          int64
	DBName           string
	UserName         string
	Query            string
	Calls            int64
	Errors           int64
	TotalExecTimeMS  float64
	MinExecTimeMS    float64
	MaxExecTimeMS    float64
	MeanExecTimeMS   float64
	StdDevExecTimeMS float64
	Rows             int64
	SharedBlksHit    int64
	SharedBlksRead   int64
	TempBlksWritten  int64
	LastSeenAt       time.Time
}

var pgStatStatementsColumns = []TableColumn{
	{Name: "queryid", Kind: KindInt64},
	{Name: "db_name", Kind: KindText},
	{Name: "user_name", Kind: KindText},
	{Name: "query", Kind: KindText},
	{Name: "calls", Kind: KindInt64},
	{Name: "errors", Kind: KindInt64},
	{Name: "total_exec_time", Kind: KindFloat64},
	{Name: "min_exec_time", Kind: KindFloat64},
	{Name: "max_exec_time", Kind: KindFloat64},
	{Name: "mean_exec_time", Kind: KindFloat64},
	{Name: "stddev_exec_time", Kind: KindFloat64},
	{Name: "rows", Kind: KindInt64},
	{Name: "shared_blks_hit", Kind: KindInt64},
	{Name: "shared_blks_read", Kind: KindInt64},
	{Name: "temp_blks_written", Kind: KindInt64},
}

// StatStatementRows returns a snapshot of live statement statistics bridged
// from m's bound StatStatementsProvider. Returns ErrExtensionNotFound (SQLSTATE
// 42704) when the pg_stat_statements extension is not enabled in m.
func (m *Manager) StatStatementRows(opts StatSnapshotOptions) ([]StatStatementRow, error) {
	if m == nil || !m.IsEnabled("pg_stat_statements") {
		return nil, errNotFound("pg_stat_statements")
	}
	provider := m.StatStatementsProvider()
	if provider == nil {
		return nil, nil
	}
	return SnapshotStatStatementRows(provider, opts), nil
}

// SnapshotStatStatementRows converts a StatStatementsProvider snapshot into
// PostgreSQL pg_stat_statements view rows.
func SnapshotStatStatementRows(provider StatStatementsProvider, opts StatSnapshotOptions) []StatStatementRow {
	if provider == nil {
		return nil
	}
	items := provider.Snapshot(opts)
	rows := make([]StatStatementRow, len(items))
	for i := range items {
		it := &items[i]
		rows[i] = StatStatementRow{
			QueryID:          int64(it.QueryID),
			DBName:           it.DBName,
			UserName:         it.UserName,
			Query:            it.NormalizedQuery,
			Calls:            int64(it.Calls),
			Errors:           int64(it.Errors),
			TotalExecTimeMS:  float64(it.TotalExecTimeNs) / nsPerMS,
			MinExecTimeMS:    float64(it.MinExecTimeNs) / nsPerMS,
			MaxExecTimeMS:    float64(it.MaxExecTimeNs) / nsPerMS,
			MeanExecTimeMS:   it.MeanExecTimeNs / nsPerMS,
			StdDevExecTimeMS: it.StdDevExecTimeNs / nsPerMS,
			Rows:             it.Rows,
			SharedBlksHit:    it.SharedBlksHit,
			SharedBlksRead:   it.SharedBlksRead,
			TempBlksWritten:  it.TempBlksWritten,
			LastSeenAt:       it.LastSeenAt,
		}
	}
	return rows
}

// ResetStatStatements clears m's bound StatStatementsProvider when
// pg_stat_statements is enabled.
func (m *Manager) ResetStatStatements() error {
	if m == nil || !m.IsEnabled("pg_stat_statements") {
		return errNotFound("pg_stat_statements")
	}
	if provider := m.StatStatementsProvider(); provider != nil {
		provider.Reset()
	}
	return nil
}

type boundStatStatementsTable struct {
	manager *Manager
}

func (t *boundStatStatementsTable) Columns() []TableColumn {
	return pgStatStatementsColumns
}

func (t *boundStatStatementsTable) Scan(args []Arg, yield func(row []Arg) bool) error {
	if t.manager == nil {
		return nil
	}
	provider := t.manager.StatStatementsProvider()
	if provider == nil {
		return nil
	}
	var opts StatSnapshotOptions
	if len(args) >= 1 && args[0].Kind == KindInt64 && args[0].Int64 > 0 {
		opts.Limit = int(args[0].Int64)
	}
	items := provider.Snapshot(opts)
	var row [15]Arg
	for i := range items {
		it := &items[i]
		row[0] = Int64Arg(int64(it.QueryID))
		row[1] = TextArg([]byte(it.DBName))
		row[2] = TextArg([]byte(it.UserName))
		row[3] = TextArg([]byte(it.NormalizedQuery))
		row[4] = Int64Arg(int64(it.Calls))
		row[5] = Int64Arg(int64(it.Errors))
		row[6] = Float64Arg(float64(it.TotalExecTimeNs) / nsPerMS)
		row[7] = Float64Arg(float64(it.MinExecTimeNs) / nsPerMS)
		row[8] = Float64Arg(float64(it.MaxExecTimeNs) / nsPerMS)
		row[9] = Float64Arg(it.MeanExecTimeNs / nsPerMS)
		row[10] = Float64Arg(it.StdDevExecTimeNs / nsPerMS)
		row[11] = Int64Arg(it.Rows)
		row[12] = Int64Arg(it.SharedBlksHit)
		row[13] = Int64Arg(it.SharedBlksRead)
		row[14] = Int64Arg(it.TempBlksWritten)
		if !yield(row[:]) {
			break
		}
	}
	return nil
}

type boundStatStatementsReset struct {
	manager *Manager
}

func (r *boundStatStatementsReset) EvalInto(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	if r.manager != nil {
		if provider := r.manager.StatStatementsProvider(); provider != nil {
			provider.Reset()
		}
	}
	return dst, KindNull, true, nil
}

func registerStatStatements() {
	defaultRegistry.MustRegister(&Extension{
		Name:        "pg_stat_statements",
		Version:     "1.11",
		Comment:     "track planning and execution statistics of all SQL statements executed",
		Schema:      "public",
		Relocatable: true,
		OnEnable: func(m *Manager, _ string) error {
			// Lazily attach a host-registered default provider if none was bound yet.
			if m.StatStatementsProvider() == nil {
				if fn := statStatementsFactoryHook.Load(); fn != nil && *fn != nil {
					if p := (*fn)(); p != nil {
						m.statProvider.CompareAndSwap(nil, &p)
					}
				}
			}
			return nil
		},
		ScalarFuncs: []ScalarFuncDef{
			{
				Name:       "pg_stat_statements_reset",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindNull,
				Volatility: VolatilityVolatile,
				Func:       &boundStatStatementsReset{},
			},
		},
		TableFuncs: []TableFuncDef{
			{
				Name:    "pg_stat_statements",
				Columns: pgStatStatementsColumns,
				Func:    &boundStatStatementsTable{},
			},
		},
		BindScalar: func(m *Manager, def ScalarFuncDef) ScalarFuncDef {
			if def.Name == "pg_stat_statements_reset" {
				def.Func = &boundStatStatementsReset{manager: m}
			}
			return def
		},
		BindTable: func(m *Manager, def TableFuncDef) TableFuncDef {
			if def.Name == "pg_stat_statements" {
				def.Func = &boundStatStatementsTable{manager: m}
			}
			return def
		},
	})
}
