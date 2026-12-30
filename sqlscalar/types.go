package sqlscalar

import (
	"errors"
	"fmt"
	"time"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibedb-ext/qcell"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibejson"
)

// ValueType identifies one runtime result-value kind.
type ValueType uint16

const (
	TypeAny ValueType = iota
	TypeNull
	TypeBool
	TypeNumber
	TypeString
	TypeJSON
)

// OutputRepresentation records how a projected value is rendered.
type OutputRepresentation uint8

const (
	OutputJSON OutputRepresentation = iota
	OutputSQLBool
	OutputSQLNumber
	OutputSQLText
	OutputSQLInt8
	OutputSQLFloat8
	OutputSQLVarchar
	OutputSQLBPChar
	OutputSQLName
)

// Cell is the compact result-column value representation shared with qcell.
type Cell = qcell.Cell

// CellKind aliases qcell.Kind.
type CellKind = qcell.Kind

const CellMissing = qcell.CellMissing

// Op aliases filterterm.Op.
type Op = filterterm.Op

const (
	Eq = filterterm.Eq
	Ne = filterterm.Ne
	Lt = filterterm.Lt
	Le = filterterm.Le
	Gt = filterterm.Gt
	Ge = filterterm.Ge
)

// Tri is a three-valued SQL boolean (false, true, unknown/NULL).
type Tri uint8

const (
	TriFalse Tri = iota
	TriTrue
	TriUnknown
)

func boolTri(b bool) Tri {
	if b {
		return TriTrue
	}
	return TriFalse
}

func notTri(t Tri) Tri {
	switch t {
	case TriTrue:
		return TriFalse
	case TriFalse:
		return TriTrue
	default:
		return TriUnknown
	}
}

func acceptSign(sign int, op Op) bool {
	switch op {
	case Eq:
		return sign == 0
	case Ne:
		return sign != 0
	case Lt:
		return sign < 0
	case Le:
		return sign <= 0
	case Gt:
		return sign > 0
	case Ge:
		return sign >= 0
	default:
		return false
	}
}

// Clock is the time the SQL date/time value functions report for one
// execution, in microseconds since the Unix epoch (UTC).
type Clock struct {
	Transaction int64
	Statement   int64
	Submitted   int64
}

func microsTime(us int64) time.Time {
	return time.UnixMicro(us).UTC()
}

// ErrNotReplayable reports an expression that reads local state (a clock,
// randomness, a sequence) under Replay mode.
var ErrNotReplayable = errors.New("sqlscalar: expression depends on local state during replicated apply")

// ErrScalarType reports a scalar expression runtime type mismatch.
var ErrScalarType = errors.New("sqlscalar: scalar expression type mismatch")

// ErrInvalidPattern reports an invalid LIKE or regular expression pattern.
var ErrInvalidPattern = errors.New("sqlscalar: invalid pattern")

// ErrFloat8Overflow reports a double-precision float overflow.
var ErrFloat8Overflow = errors.New("sqlscalar: value out of range for type double precision")

// ErrAggregateBudget aliases qcell.ErrAggregateBudget.
var ErrAggregateBudget = qcell.ErrAggregateBudget

// ScalarTypeError is a positioned runtime type failure.
type ScalarTypeError struct {
	Pos       int
	Operation string
	Left      ValueType
	Right     ValueType
}

func (e *ScalarTypeError) Error() string {
	if e.Right == TypeAny {
		return fmt.Sprintf("sqlscalar: scalar %s at byte %d does not accept %s: %v",
			e.Operation, e.Pos, scalarValueTypeName(e.Left), ErrScalarType)
	}
	return fmt.Sprintf("sqlscalar: scalar %s at byte %d does not accept %s and %s: %v",
		e.Operation, e.Pos, scalarValueTypeName(e.Left), scalarValueTypeName(e.Right), ErrScalarType)
}

func (e *ScalarTypeError) Unwrap() error { return ErrScalarType }
func (e *ScalarTypeError) Position() int { return e.Pos }

// SequenceProvider backs nextval/currval/lastval/setval scalar functions.
type SequenceProvider interface {
	NextVal(name string) (int64, error)
	CurrVal(name string) (int64, error)
	SetVal(name string, value int64, isCalled bool) (int64, error)
	LastVal() (int64, error)
}

// CatalogFuncProvider backs PostgreSQL session and catalog introspection
// scalar functions.
type CatalogFuncProvider interface {
	CurrentDatabase() string
	CurrentUser() string
	CurrentSchema() string
	SerialSequence(table, column string) (string, bool)
	IndexDef(indexOID int64, columnNo int) (string, bool)
	ConstraintDef(constraintOID int64) (string, bool)
}

// SessionSettingProvider backs current_setting and set_config.
type SessionSettingProvider interface {
	CurrentSetting(name string, missingOK bool) (value string, valid bool, err error)
	SetConfig(name, value string, valueValid, isLocal bool) (outValue string, outValid bool, err error)
}

// Host supplies optional callbacks for host-specific features (extensions,
// UDFs, daterange helpers, graph reads, BM25 SCORE(), scalar subqueries, and
// array-quantifier / conditional evaluation). A nil Host disables optional
// features while keeping all pure SQL scalar evaluation self-contained.
type Host interface {
	IsExtOrCustomFunc(name string) bool
	EvalExtOrCustomFunc(s *State, name string, argIdx []int32, arena *[]byte) (ScalarValue, error)
	IsPGCryptoEnabled() bool
	EvalDateRangeBoundIfRange(input string, upper bool, arena *[]byte) (ScalarValue, bool)
	EvalDateRangeOverlaps(left, right string) (bool, bool)
	ExtScalarFuncValueType(name string) (ValueType, bool)
	IsBuiltinSQLStringFunc(name string) bool
	GraphValue(s *State, name string, argIdx []int32, arena *[]byte, intermediate *qcell.IntermediateBudget, charge *int64) (ScalarValue, error)
	EvalScore(ctx *EvalCtx, node *Node) (ScalarValue, error)
	EvalSubquery(ctx *EvalCtx, node *Node) (ScalarValue, error)
	EvalConditional(ctx *EvalCtx, node *Node) (ScalarValue, error)
	EvalArrayQuant(s *State, pred *Predicate, left Scalar) Tri
	CompareSQLPathScalarsSemantic(sem SemanticOrder, pos int, left Scalar, op Op, right Scalar) (Tri, error)
	EvalBinaryExt(s *State, node *Node, left, right ScalarValue, arena *[]byte) (ScalarValue, bool, error)
}

// DependencySource supplies dependency column cells to EvalNodes.
type DependencySource interface {
	Cell(dep, row int) Cell
}

// NodeKind selects the compiled scalar node operation.
type NodeKind uint8

const (
	NodeDependency NodeKind = iota
	NodeLiteral
	NodeNull
	NodeUnary
	NodeBinary
	NodeCast
	NodeCase
	NodeConditional
	NodeBoolean
	NodeScore
	NodeFunc
	NodePredicate
	NodeSubquery
)

// Node is one compiled postorder scalar evaluation node.
type Node struct {
	Kind              NodeKind
	Op                sqlast.ScalarOp
	Cast              sqlast.ScalarCastTarget
	Left              int32
	Right             int32
	Dependency        int32
	CaseIndex         int32
	ConditionalIndex  int32
	Skip              int32
	Operand           sqlast.Operand
	Pos               int
	Bound             Scalar
	Known             bool
	Representation    OutputRepresentation
	FuncName          string
	FuncArgs          []int32
	CompiledRegex     *CompiledPGRegexp
	BoundRegex        *CompiledPGRegexp
	ArrayParam        bool
	BoundArray        []Scalar
	BoundArrayHasNull bool
	BoundArrayIsNull  bool
	IsJSON            bool
	IsJSONB           bool
	IsQChar           bool
	IsOID             bool
	IsName            bool
	IsInterval        bool
	IsTimestamp       bool
	TimestampKind     sqlast.TimestampTypeKind
	TypeMod           int32
	SubqueryIndex     int32
	SQLType           sqlast.SQLType
	JSONStep          bool
}

// Predicate is one compiled scalar predicate node.
type Predicate struct {
	Kind        sqlast.ExprKind
	Op          sqlast.CmpOp
	Sem         SemanticOrder
	Left        int32
	Right       int32
	Kids        []int32
	Negated     bool
	PathCompare bool
	Insensitive bool
	Pos         int
	Start       int32
	End         int32
	LeftDom     CaseDomain
	RightDom    CaseDomain
}

// CaseDomain identifies the static SQL category enforced for CASE operands
// and results.
type CaseDomain uint8

const (
	CaseDomainAny CaseDomain = iota
	CaseDomainNull
	CaseDomainBool
	CaseDomainNumber
	CaseDomainString
	CaseDomainJSON
)

// CaseRange addresses a contiguous slice of postorder nodes ending at Root.
type CaseRange struct {
	Start int32
	End   int32
	Root  int32
}

// CaseArm is one WHEN ... THEN ... branch of a compiled CASE expression.
type CaseArm struct {
	Condition int32
	Match     CaseRange
	MatchDom  CaseDomain
	MatchPos  int
	Result    CaseRange
	ResultDom CaseDomain
	ResultPos int
}

// Case is a compiled simple or searched CASE expression.
type Case struct {
	Simple      bool
	Sem         SemanticOrder
	SimpleDom   CaseDomain
	Domain      CaseDomain
	Selector    CaseRange
	SelectorDom CaseDomain
	SelectorPos int
	ArmStart    int32
	ArmCount    int32
	Fallback    CaseRange
	FallbackDom CaseDomain
	FallbackPos int
}

// ScalarValue pairs a classified Scalar with an optional direct Cell.
type ScalarValue struct {
	Value  Scalar
	Cell   Cell
	Direct bool
	Exact  bool
}

// EvalCtx holds per-row transient evaluation state and resource bounds.
// State reuses a single EvalCtx instance across nodes in EvalNodes, so Host
// callbacks must not retain the pointer past the call.
type EvalCtx struct {
	Deps         DependencySource
	Row          int
	Arena        *[]byte
	Budget       *qcell.AggregateBudget
	Intermediate *qcell.IntermediateBudget
	Charge       *int64
	Cancel       *qcell.CancelFlag
}

// State is the reusable, single-owner evaluation state for compiled scalar
// nodes.
type State struct {
	Nodes        []Node
	Predicates   []Predicate
	PredRoots    []int32
	Cases        []Case
	CaseArms     []CaseArm
	Values       []ScalarValue
	OutputValues []ScalarValue
	EvalArena    []byte
	evalCtx      EvalCtx
	Decimal      Decimal
	Replay       bool
	Clock        Clock
	Sequences    SequenceProvider
	CatalogFuncs CatalogFuncProvider
	Settings     SessionSettingProvider
	Host         Host
}

// ReplayError refuses, under Replay mode, a function whose result the
// execution's clock does not determine.
func (s *State) ReplayError(name string) error {
	set := true
	switch name {
	case "now", "transaction_timestamp", "current_timestamp", "localtimestamp",
		"current_time", "localtime", "current_date":
		set = s.Clock.Transaction != 0
	case "statement_timestamp":
		set = s.Clock.Statement != 0
	case "clock_timestamp":
		set = s.Clock.Submitted != 0
	case "gen_random_uuid", "nextval", "currval", "lastval", "setval", "current_setting", "set_config":
		set = false
	}
	if set {
		return nil
	}
	return fmt.Errorf("%w: %s()", ErrNotReplayable, name)
}

func (s *State) isExtOrCustomFunc(name string) bool {
	return s.Host != nil && s.Host.IsExtOrCustomFunc(name)
}

func (s *State) evalExtOrCustomFunc(name string, argIdx []int32, arena *[]byte) (ScalarValue, error) {
	if s.Host == nil {
		return ScalarValue{}, fmt.Errorf("%w: unknown function %s()", ErrScalarType, name)
	}
	return s.Host.EvalExtOrCustomFunc(s, name, argIdx, arena)
}

func (s *State) pgCryptoEnabled() bool {
	return s.Host != nil && s.Host.IsPGCryptoEnabled()
}

func (s *State) evalDateRangeBoundIfRange(input string, upper bool, arena *[]byte) (ScalarValue, bool) {
	if s.Host == nil {
		return ScalarValue{}, false
	}
	return s.Host.EvalDateRangeBoundIfRange(input, upper, arena)
}

func (s *State) extScalarFuncValueType(name string) (ValueType, bool) {
	if s.Host == nil {
		return TypeAny, false
	}
	return s.Host.ExtScalarFuncValueType(name)
}

func (s *State) isBuiltinSQLStringFunc(name string) bool {
	if s.Host != nil {
		return s.Host.IsBuiltinSQLStringFunc(name)
	}
	switch name {
	case "lower", "upper", "concat", "concat_ws", "trim", "btrim", "ltrim", "rtrim",
		"replace", "substring", "substr", "left", "right", "split_part", "reverse",
		"repeat", "lpad", "rpad", "initcap", "md5", "chr", "translate",
		"regexp_substr", "similar_to_escape", "regexp_replace",
		"json_extract_path_text", "jsonb_extract_path_text", "jsonb_pretty",
		"array_dims", "array_to_string", "current_setting", "set_config",
		"current_schema", "current_database", "current_catalog",
		"current_user", "session_user", "current_role", "version",
		"format_type", "obj_description", "col_description",
		"pg_get_expr", "pg_get_serial_sequence", "pg_get_indexdef", "pg_get_constraintdef":
		return true
	}
	return false
}

const maxRetainedScalarEvalArenaBytes = 64 << 10

var zeroNumberBytes = []byte("0")

// ResetEvalArena clears the reusable per-row evaluation arena, dropping oversized
// backing buffers above 64 KiB so a single huge row does not pin memory.
func (s *State) ResetEvalArena() {
	if s == nil {
		return
	}
	if cap(s.EvalArena) > maxRetainedScalarEvalArenaBytes {
		s.EvalArena = nil
		return
	}
	s.EvalArena = s.EvalArena[:0]
}

// ClearValues zeros retained cell references in Values and OutputValues so
// callers do not pin dead arenas between executions.
func (s *State) ClearValues() {
	if s == nil {
		return
	}
	clear(s.Values)
	clear(s.OutputValues)
	s.evalCtx = EvalCtx{}
}

func checkedAddInt64(a, b int64) (int64, bool) { return filterterm.AddInt64(a, b) }
func absInt64(v int64) uint64                  { return filterterm.AbsInt64(v) }
func uintDigits(v uint64) int                  { return filterterm.UintDigits(v) }
func intDigits64(v int64) int                  { return uintDigits(absInt64(v)) }
func saturatedBytes(a, b int64) int64          { return qcell.SaturatedBytes(a, b) }
func saturatedProduct(a, b int64) int64        { return qcell.SaturatedProduct(a, b) }
func boolInt(v bool) int                       { return qcell.BoolInt(v) }

func resizeSlice[T any](s []T, n int) []T {
	if cap(s) >= n {
		return s[:n]
	}
	return make([]T, n)
}

var _ vibejson.Index
