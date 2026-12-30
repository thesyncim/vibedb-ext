package txspill

import (
	"errors"
	"hash/crc32"
)

var (
	// ErrTransactionTooLarge reports a transaction or statement buffer whose
	// distinct write keys or spill bytes exceed the configured bound.
	ErrTransactionTooLarge = errors.New("vibedb: transaction exceeds the table write-batch bound")

	// ErrStagedCommitCorrupt reports a damaged staged transaction entry or
	// record detected by bounds or CRC-32C verification.
	ErrStagedCommitCorrupt = errors.New("vibedb: corrupt staged transaction")
)

// StagedCRCTable is the Castagnoli CRC-32C table used to checksum spill
// entries and staged records.
var StagedCRCTable = crc32.MakeTable(crc32.Castagnoli)

// Mutation is one table's staged row image for a primary key.
type Mutation struct {
	Bytes            []byte
	Remove           bool
	Existed          bool
	ConflictRevision uint64
}

// Document returns the staged row image. The slice is valid until the next
// write to this entry or the end of the transaction, whichever comes first.
func (m *Mutation) Document() []byte { return m.Bytes }

// Region identifies one aligned byte range mapped from a Spill file.
type Region struct {
	Off uint64
	Mem []byte
}

// Mapping is one live mapping of a Spill file. Only hash tables are mapped
// writable: their blocks are allocated before the mapping is written, so a
// full disk surfaces as an allocation or pwrite error, never a fault.
type Mapping struct {
	Off      uint64
	Mem      []byte
	Writable bool
}
