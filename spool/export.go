package spool

// RelationSpool is the exported, single-owner columnar materialization spool
// backed by immutable byte slabs. Its zero value is ready for use.
type RelationSpool = relationSpool

// StatementFrame holds the active intermediate-memory budget account for a
// RelationSpool operation.
type StatementFrame = statementFrame

// IntermediateBudget tracks bounded intermediate materialization bytes.
type IntermediateBudget = intermediateBudget

// SpoolCell is a 24-byte pointer-free cell descriptor inside a RelationSpool.
type SpoolCell = spoolCell

// SpoolColumn pairs a pointer-free slice of SpoolCells with an optional owner.
type SpoolColumn = spoolColumn

// SpoolSpan locates bytes stored in a RelationSpool's slabs without pointers.
type SpoolSpan = spoolSpan

// NewStatementFrame returns a StatementFrame bounded to limit bytes.
func NewStatementFrame(limit int64) *StatementFrame {
	return &statementFrame{intermediate: intermediateBudget{limit: limit}}
}

// Rows returns the number of materialized rows in s.
func (s *RelationSpool) Rows() int {
	if s == nil {
		return 0
	}
	return s.rows
}

// Columns returns the number of columns in s.
func (s *RelationSpool) Columns() int {
	if s == nil {
		return 0
	}
	return len(s.columns)
}

// DataBytes returns the total logical payload bytes stored in s's slabs.
func (s *RelationSpool) DataBytes() int { return s.dataBytes() }

// DataCapacity returns the total allocated capacity across s's slabs.
func (s *RelationSpool) DataCapacity() int { return s.dataCapacity() }

// Reset clears row and cell state while retaining warmed slab storage.
func (s *RelationSpool) Reset() { s.reset() }

// Release returns warmed backing storage to the shared pool.
func (s *RelationSpool) Release() { s.release() }

// Begin prepares s for a known-size publication of rows x columns and payload bytes.
func (s *RelationSpool) Begin(rows, columns int, payload int64) error {
	return s.begin(rows, columns, payload)
}

// BeginGrow prepares s for an incremental unknown-size publication.
func (s *RelationSpool) BeginGrow(rows, columns int) error {
	return s.beginGrow(rows, columns)
}

// Materialize streams cursor rows into owned columnar storage in a single pass.
func (s *RelationSpool) Materialize(
	cursor Cursor,
	columns int,
	frame *StatementFrame,
	cancel *CancelFlag,
	resource string,
) (int64, error) {
	return s.materialize(cursor, columns, frame, cancel, resource)
}

// RawAt returns the raw JSON spelling bytes for (col, row).
func (s *RelationSpool) RawAt(col, row int) []byte { return s.rawAt(col, row) }

// KindAt returns the ValueType of (col, row).
func (s *RelationSpool) KindAt(col, row int) ValueType {
	switch s.kindAt(col, row) {
	case kindBool:
		return TypeBool
	case kindNumber:
		return TypeNumber
	case kindString:
		return TypeString
	case kindContainer:
		return TypeJSON
	default:
		return TypeNull
	}
}

// IsMissingAt reports whether (col, row) represents an absent path/missing value.
func (s *RelationSpool) IsMissingAt(col, row int) bool { return s.isMissingAt(col, row) }

// RetainedBytes returns the exact retained byte estimate for rows x columns and payload.
func RetainedBytes(rows, columns int, payload int64) int64 {
	return relationSpoolRetainedBytes(rows, columns, payload)
}
