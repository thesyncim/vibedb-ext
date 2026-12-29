package indexcodec

import (
	"strings"

	"github.com/thesyncim/vibevec/sparsevec"
)

// SparseCatalogSidecarFilename is the JSON catalog filename for sparsevec sidecars.
const SparseCatalogSidecarFilename = "sparsevec_indexes.json"

// SparseMapMagic identifies SHA256-checksummed sparsevec docID map sidecars.
var SparseMapMagic = [8]byte{'V', 'S', 'M', 'A', 'P', '0', '0', '1'}

// SparseIndexMeta stores persistent metadata for one sparsevec sidecar index.
type SparseIndexMeta struct {
	Table        string `json:"table"`
	Name         string `json:"name"`
	ColumnPath   string `json:"column_path"`
	Dim          uint32 `json:"dim"`
	Quantization string `json:"quantization"`
	FileBase     string `json:"file_base"`
}

// SparseCatalogFile is the versioned JSON catalog envelope for sparsevec indexes.
type SparseCatalogFile struct {
	Version int               `json:"version"`
	Indexes []SparseIndexMeta `json:"indexes,omitempty"`
}

// ParseSparseQuant parses a sparsevec quantization mode name (default QuantU16).
func ParseSparseQuant(s string) sparsevec.Quantization {
	if eqFoldASCII(strings.TrimSpace(s), "u8") {
		return sparsevec.QuantU8
	}
	return sparsevec.QuantU16
}

// NewSparseIndexConfig constructs a sparsevec.Config from persisted metadata,
// defaulting zero Dim to sparsevec.DefaultBGEM3Dim.
func NewSparseIndexConfig(meta SparseIndexMeta) sparsevec.Config {
	dim := meta.Dim
	if dim == 0 {
		dim = sparsevec.DefaultBGEM3Dim
	}
	return sparsevec.Config{
		Dim:          dim,
		Quantization: ParseSparseQuant(meta.Quantization),
	}
}
