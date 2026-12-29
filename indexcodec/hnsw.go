package indexcodec

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"strings"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibejson"
	jsondoc "github.com/thesyncim/vibejson/document"
	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibekit/crc32c"
	"github.com/thesyncim/vibevec/hnsw"
)

const (
	// HNSWCatalogSidecarFilename is the JSON catalog filename for HNSW sidecars.
	HNSWCatalogSidecarFilename = "hnsw_indexes.json"
	// HNSWMaxEfSearch bounds ef_search and ef_construction DDL parameters.
	HNSWMaxEfSearch = 65536
)

var (
	// HNSWMapMagic identifies SHA256-checksummed HNSW docID map sidecars.
	HNSWMapMagic = [8]byte{'V', 'H', 'M', 'A', 'P', '0', '0', '1'}
	// VVR1MapMagic identifies CRC32C-checksummed VVR1 ordinal->docID map sidecars.
	VVR1MapMagic = [8]byte{'V', 'V', 'R', 'M', 'A', 'P', '0', '1'}
)

// HNSWIndexMeta stores persistent metadata for one HNSW sidecar index.
type HNSWIndexMeta struct {
	Table          string `json:"table"`
	Name           string `json:"name"`
	ColumnPath     string `json:"column_path"`
	Dim            int    `json:"dim"`
	Metric         string `json:"metric"`
	Quantization   string `json:"quantization"`
	KeepFloat32    bool   `json:"keep_float32"`
	M              int    `json:"m"`
	EfConstruction int    `json:"ef_construction"`
	EfSearch       int    `json:"ef_search"`
	RaBitQBits     int    `json:"rabitq_bits,omitempty"`
	UseVVR1        bool   `json:"use_vvr1,omitempty"`
	FileBase       string `json:"file_base"`
}

// HNSWCatalogFile is the versioned JSON catalog envelope for HNSW indexes.
type HNSWCatalogFile struct {
	Version int             `json:"version"`
	Indexes []HNSWIndexMeta `json:"indexes,omitempty"`
}

// HNSWConfig constructs an hnsw.Config from persisted metadata and parsed enums.
func HNSWConfig(meta HNSWIndexMeta, metric hnsw.Metric, quant hnsw.Quantization, dim, initialCap int) hnsw.Config {
	return hnsw.Config{
		Dim:             dim,
		Metric:          metric,
		Quantization:    quant,
		KeepFloat32:     meta.KeepFloat32,
		M:               meta.M,
		EfConstruction:  meta.EfConstruction,
		EfSearch:        meta.EfSearch,
		InitialCapacity: initialCap,
	}
}

// ParseHNSWMetricName parses an HNSW metric or pgvector opclass name.
func ParseHNSWMetricName(s string) (hnsw.Metric, string, error) {
	trimmed := strings.TrimSpace(s)
	switch {
	case trimmed == "" || eqFoldASCII(trimmed, "cosine") || eqFoldASCII(trimmed, "cos") || eqFoldASCII(trimmed, "vector_cosine_ops"):
		return hnsw.MetricCosine, "cosine", nil
	case eqFoldASCII(trimmed, "l2") || eqFoldASCII(trimmed, "euclidean") || eqFoldASCII(trimmed, "vector_l2_ops"):
		return hnsw.MetricL2, "l2", nil
	case eqFoldASCII(trimmed, "ip") || eqFoldASCII(trimmed, "inner_product") || eqFoldASCII(trimmed, "dot") || eqFoldASCII(trimmed, "vector_ip_ops"):
		return hnsw.MetricInnerProduct, "ip", nil
	default:
		return 0, "", fmt.Errorf("indexcodec: unsupported HNSW metric %q (expected 'cosine', 'l2', or 'ip')", s)
	}
}

// ParseHNSWQuantName parses an HNSW quantization mode name.
func ParseHNSWQuantName(s string) (hnsw.Quantization, string, error) {
	q, _, norm, err := ParseHNSWQuantAndRBQ(s)
	return q, norm, err
}

// ParseHNSWQuantAndRBQ parses an HNSW quantization mode and optional RaBitQ bit width.
func ParseHNSWQuantAndRBQ(s string) (hnsw.Quantization, int, string, error) {
	q, rbqBits, _, norm, err := ParseHNSWQuantOptions(s)
	return q, rbqBits, norm, err
}

// ParseHNSWQuantOptions parses quantization, RaBitQ bit width, VVR1 flag, and canonical name.
func ParseHNSWQuantOptions(s string) (hnsw.Quantization, int, bool, string, error) {
	trimmed := strings.TrimSpace(s)
	switch {
	case trimmed == "" || eqFoldASCII(trimmed, "sq8"):
		return hnsw.QuantSQ8, 0, false, "sq8", nil
	case eqFoldASCII(trimmed, "sq4"):
		return hnsw.QuantSQ4, 0, false, "sq4", nil
	case eqFoldASCII(trimmed, "f32") || eqFoldASCII(trimmed, "float32") || eqFoldASCII(trimmed, "none"):
		return hnsw.QuantNone, 0, false, "f32", nil
	case eqFoldASCII(trimmed, "rabitq2") || eqFoldASCII(trimmed, "rbq2"):
		return hnsw.QuantSQ4, 2, false, "rabitq2", nil
	case eqFoldASCII(trimmed, "rabitq4") || eqFoldASCII(trimmed, "rbq4") || eqFoldASCII(trimmed, "rabitq"):
		return hnsw.QuantSQ4, 4, false, "rabitq4", nil
	case eqFoldASCII(trimmed, "vamana2") || eqFoldASCII(trimmed, "vvr2"):
		return hnsw.QuantSQ4, 2, true, "vamana2", nil
	case eqFoldASCII(trimmed, "vamana") || eqFoldASCII(trimmed, "vamana4") || eqFoldASCII(trimmed, "vvr1") || eqFoldASCII(trimmed, "vvr4"):
		return hnsw.QuantSQ4, 4, true, "vamana4", nil
	default:
		return 0, 0, false, "", fmt.Errorf("indexcodec: unsupported HNSW quantization %q (expected 'sq8', 'sq4', 'f32', 'rabitq2', 'rabitq4', 'vamana2', or 'vamana4')", s)
	}
}

// HNSWRBQLists computes the default IVF coarse list count for n vectors.
func HNSWRBQLists(n int) int {
	if n < 64 {
		return 1
	}
	k := int(math.Sqrt(float64(n)))
	if k < 1 {
		return 1
	}
	if k > 256 {
		return 256
	}
	return k
}

// HNSWRBQNProbe computes the IVF nprobe count from list count, ef, and searchK.
func HNSWRBQNProbe(kLists, ef, searchK int) int {
	if kLists <= 1 {
		return kLists
	}
	var nprobe int
	if ef > 0 {
		nprobe = ef / 2
		if nprobe < 4 {
			nprobe = 4
		}
	} else {
		nprobe = max(32, (kLists+3)/4)
	}
	if minForK := max(1, (searchK+7)/8); nprobe < minForK {
		nprobe = minForK
	}
	if nprobe > kLists {
		return kLists
	}
	return nprobe
}

// CmpHNSWSearchResult compares two HNSW search results by ascending Distance, then ID.
func CmpHNSWSearchResult(a, b hnsw.SearchResult) int {
	if a.Distance < b.Distance {
		return -1
	}
	if a.Distance > b.Distance {
		return 1
	}
	if a.ID < b.ID {
		return -1
	}
	if a.ID > b.ID {
		return 1
	}
	return 0
}

// ExtractVectorFromJSON extracts a float32 vector from doc at colPtr into dst[:0].
// Returns (vec, strScratch, true, nil) when present and non-null,
// (dst[:0], strScratch, false, nil) when absent or null, or an error when malformed.
func ExtractVectorFromJSON(colPtr vibejson.CompiledPointer, doc []byte, dst []float32, strScratch []byte) ([]float32, []byte, bool, error) {
	val, found, err := colPtr.GetRaw(doc)
	if err != nil {
		return dst[:0], strScratch, false, err
	}
	if !found || val.IsNull() {
		return dst[:0], strScratch, false, nil
	}
	switch val.Kind() {
	case jsondoc.Array:
		vec, err := ext.ParseVectorTextF32(dst[:0], val.Bytes())
		if err != nil {
			return vec[:0], strScratch, false, err
		}
		if len(vec) == 0 {
			return vec[:0], strScratch, false, nil
		}
		return vec, strScratch, true, nil
	case jsondoc.String:
		raw := val.Bytes()
		var text []byte
		if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' && bytes.IndexByte(raw[1:len(raw)-1], '\\') < 0 {
			text = raw[1 : len(raw)-1]
		} else {
			var decoded string
			if decErr := json.Unmarshal(raw, &decoded); decErr != nil {
				return dst[:0], strScratch, false, decErr
			}
			strScratch = append(strScratch[:0], decoded...)
			text = strScratch
		}
		vec, err := ext.ParseVectorTextF32(dst[:0], text)
		if err != nil {
			return vec[:0], strScratch, false, err
		}
		if len(vec) == 0 {
			return vec[:0], strScratch, false, nil
		}
		return vec, strScratch, true, nil
	default:
		return dst[:0], strScratch, false, fmt.Errorf("indexcodec: HNSW vector column must be a vector string or JSON number array, got %v", val.Kind())
	}
}

// ParseHNSWQueryVectorParam parses a query parameter (string, []byte,
// vibejson.RawValue, or []float32) into dst[:0].
func ParseHNSWQueryVectorParam(dst []float32, arg any) ([]float32, bool) {
	switch v := arg.(type) {
	case string:
		vec, err := ext.ParseVectorTextF32(dst[:0], byteview.Bytes(v))
		if err != nil || len(vec) == 0 {
			return dst[:0], false
		}
		return vec, true
	case []byte:
		vec, err := ext.ParseVectorTextF32(dst[:0], v)
		if err != nil || len(vec) == 0 {
			return dst[:0], false
		}
		return vec, true
	case vibejson.RawValue:
		vec, err := ext.ParseVectorTextF32(dst[:0], v.Bytes())
		if err != nil || len(vec) == 0 {
			return dst[:0], false
		}
		return vec, true
	case []float32:
		if len(v) == 0 {
			return dst[:0], false
		}
		dst = append(dst[:0], v...)
		return dst, true
	default:
		return dst[:0], false
	}
}

// AppendVVR1Map encodes docIDs in the CRC32C-checksummed VVRMAP01 binary format
// (`[magic 8][count u32][docIDs u64*count][crc32c u32]`) into dst[:0].
func AppendVVR1Map(dst []byte, docIDs []uint64) []byte {
	need := 8 + 4 + len(docIDs)*8 + 4
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}
	copy(dst[:8], VVR1MapMagic[:])
	binary.LittleEndian.PutUint32(dst[8:12], uint32(len(docIDs)))
	off := 12
	for _, id := range docIDs {
		binary.LittleEndian.PutUint64(dst[off:off+8], id)
		off += 8
	}
	sum := crc32.Checksum(dst[:off], crc32c.Table)
	binary.LittleEndian.PutUint32(dst[off:off+4], sum)
	return dst
}

// DecodeVVR1Map validates and decodes a CRC32C-checksummed VVRMAP01 binary payload.
func DecodeVVR1Map(raw []byte) ([]uint64, error) {
	if len(raw) < 16 || !bytes.Equal(raw[:8], VVR1MapMagic[:]) {
		return nil, errors.New("indexcodec: corrupt VVR1 docID map header")
	}
	n := int(binary.LittleEndian.Uint32(raw[8:12]))
	wantLen := 12 + n*8 + 4
	if n < 0 || len(raw) != wantLen {
		return nil, errors.New("indexcodec: corrupt VVR1 docID map length")
	}
	wantCRC := binary.LittleEndian.Uint32(raw[wantLen-4:])
	if crc32.Checksum(raw[:wantLen-4], crc32c.Table) != wantCRC {
		return nil, errors.New("indexcodec: corrupt VVR1 docID map CRC32C")
	}
	out := make([]uint64, n)
	off := 12
	for i := range n {
		out[i] = binary.LittleEndian.Uint64(raw[off : off+8])
		off += 8
	}
	return out, nil
}
