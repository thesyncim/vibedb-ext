package indexcodec

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"github.com/thesyncim/vibedb-corpus/rangeidx"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibekit/bytemap"
)

const (
	// RangeCatalogSidecarFilename is the JSON catalog filename for range sidecars.
	RangeCatalogSidecarFilename = "range_indexes.json"
	// SidecarMapHeaderSize is the byte size of the shared sidecar map header:
	// [magic 8][version u32][tableGen u64][nextDocID u64][count u32].
	SidecarMapHeaderSize = 8 + 4 + 8 + 8 + 4
	// RangeExcludeMapVersion identifies the v2 range exclude map format.
	RangeExcludeMapVersion uint32 = 2
	// MaxSidecarMapDocID guards against corrupt headers requesting excessive memory.
	MaxSidecarMapDocID uint64 = 1 << 28
)

var (
	// RangeMapMagic identifies SHA256-checksummed range/exclude docID map sidecars.
	RangeMapMagic = [8]byte{'V', 'R', 'M', 'A', 'P', '0', '0', '1'}
	// SentinelEqualityRange is stored in PartitionedRangeIndex for pure-equality
	// EXCLUDE constraints so any duplicate partition key triggers an overlap conflict.
	SentinelEqualityRange = rangeidx.DateRange{Lower: 0, Upper: 1}
)

// RangeIndexMeta stores persistent metadata for a GiST range index or EXCLUDE constraint.
type RangeIndexMeta struct {
	Kind             string   `json:"kind"` // "gist" or "exclude"
	Table            string   `json:"table"`
	Name             string   `json:"name"`
	ColumnPath       string   `json:"column_path,omitempty"`
	PartitionColumns []string `json:"partition_columns,omitempty"`
	RangeColumn      string   `json:"range_column,omitempty"`
	WhereSQL         string   `json:"where_sql,omitempty"`
	FileBase         string   `json:"file_base"`
}

// RangeCatalogFile is the versioned JSON catalog envelope for range indexes.
type RangeCatalogFile struct {
	Version int              `json:"version"`
	Indexes []RangeIndexMeta `json:"indexes,omitempty"`
}

// RangeExcludeMapEntry represents one live (docID, key, partKey) record in a v2 exclude map.
type RangeExcludeMapEntry struct {
	DocID   uint64
	Key     []byte
	PartKey []byte
}

// AppendExcludePartitionKey encodes all WITH = partition columns of doc into a
// canonical length-framed key in dst[:0]. Returns (dst, false, nil) if any
// partition column is NULL or absent (PostgreSQL NULL never triggers EXCLUDE).
func AppendExcludePartitionKey(dst []byte, doc []byte, ptrs []vibejson.CompiledPointer) ([]byte, bool, error) {
	out := dst[:0]
	for _, ptr := range ptrs {
		val, found, err := ptr.GetRaw(doc)
		if err != nil {
			return out[:0], false, err
		}
		if !found || val.IsNull() {
			return out[:0], false, nil
		}
		raw := val.Bytes()
		kind := byte(val.Kind())
		out = append(out, kind)
		var lenBuf [4]byte
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(raw)))
		out = append(out, lenBuf[:]...)
		out = append(out, raw...)
	}
	return out, true, nil
}

// AppendRangeExcludeMap encodes entries into the SHA256-checksummed VRMAP001 v2
// binary format into dst[:0].
func AppendRangeExcludeMap(dst []byte, tableGen, nextDocID uint64, entries []RangeExcludeMapEntry) []byte {
	entryBytes := 0
	for _, e := range entries {
		entryBytes += 8 + 4 + len(e.Key) + 4 + len(e.PartKey)
	}
	need := SidecarMapHeaderSize + entryBytes + sha256.Size
	if cap(dst) < need {
		dst = make([]byte, SidecarMapHeaderSize, need)
	} else {
		dst = dst[:SidecarMapHeaderSize]
	}
	copy(dst[:8], RangeMapMagic[:])
	binary.LittleEndian.PutUint32(dst[8:12], RangeExcludeMapVersion)
	binary.LittleEndian.PutUint64(dst[12:20], tableGen)
	binary.LittleEndian.PutUint64(dst[20:28], nextDocID)
	binary.LittleEndian.PutUint32(dst[28:32], uint32(len(entries)))
	for _, e := range entries {
		dst = binary.LittleEndian.AppendUint64(dst, e.DocID)
		dst = binary.LittleEndian.AppendUint32(dst, uint32(len(e.Key)))
		dst = append(dst, e.Key...)
		dst = binary.LittleEndian.AppendUint32(dst, uint32(len(e.PartKey)))
		dst = append(dst, e.PartKey...)
	}
	sum := sha256.Sum256(dst)
	dst = append(dst, sum[:]...)
	return dst
}

// DecodeRangeExcludeMap validates and decodes a SHA256-checksummed VRMAP001 v2
// range exclude map payload into dense slabs and reverse key lookup table.
func DecodeRangeExcludeMap(raw []byte) (
	tableGen, nextDocID uint64,
	docIDToKey *bytemap.OrderedSlab,
	partSlab *bytemap.OrderedSlab,
	docPartSlot []int32,
	keyMap *bytemap.Table[uint64],
	err error,
) {
	const minSize = SidecarMapHeaderSize + sha256.Size
	if len(raw) < minSize {
		return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: truncated range exclude map file")
	}
	payloadEnd := len(raw) - sha256.Size
	sum := sha256.Sum256(raw[:payloadEnd])
	if !bytes.Equal(sum[:], raw[payloadEnd:]) || !bytes.Equal(raw[0:8], RangeMapMagic[:]) {
		return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: invalid range exclude map file")
	}
	if binary.LittleEndian.Uint32(raw[8:12]) != RangeExcludeMapVersion {
		return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: unsupported range exclude map version")
	}
	tableGen = binary.LittleEndian.Uint64(raw[12:20])
	nextDocID = binary.LittleEndian.Uint64(raw[20:28])
	count := binary.LittleEndian.Uint32(raw[28:32])
	if nextDocID > MaxSidecarMapDocID {
		return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: range exclude map nextDocID exceeds bounds")
	}
	totalKeyBytes := 0
	sorted := true
	prevID := uint64(0)
	off := SidecarMapHeaderSize
	for i := uint32(0); i < count; i++ {
		if payloadEnd-off < 12 {
			return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: truncated range exclude map entry")
		}
		docID := binary.LittleEndian.Uint64(raw[off : off+8])
		off += 8
		klen := int(binary.LittleEndian.Uint32(raw[off : off+4]))
		off += 4
		if klen < 0 || klen > payloadEnd-off-4 {
			return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: truncated range exclude map key")
		}
		off += klen
		plen := int(binary.LittleEndian.Uint32(raw[off : off+4]))
		off += 4
		if plen < 0 || plen > payloadEnd-off {
			return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: truncated range exclude map partKey")
		}
		off += plen
		if docID == 0 || docID > nextDocID {
			return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: range exclude map docID out of range")
		}
		if docID <= prevID {
			sorted = false
		}
		prevID = docID
		totalKeyBytes += klen
	}
	if off != payloadEnd {
		return 0, 0, nil, nil, nil, nil, errors.New("indexcodec: trailing bytes in range exclude map")
	}
	docIDToKey = bytemap.NewOrderedSlab(int(nextDocID)+1, totalKeyBytes)
	partSlab = bytemap.NewOrderedSlab(int(count), int(count)*16)
	docPartSlot = make([]int32, nextDocID+1)
	keyMap = bytemap.NewTable[uint64](int(count))
	if sorted {
		off = SidecarMapHeaderSize
		for i := uint32(0); i < count; i++ {
			docID := binary.LittleEndian.Uint64(raw[off : off+8])
			off += 8
			klen := int(binary.LittleEndian.Uint32(raw[off : off+4]))
			off += 4
			kb := raw[off : off+klen]
			off += klen
			plen := int(binary.LittleEndian.Uint32(raw[off : off+4]))
			off += 4
			pkb := raw[off : off+plen]
			off += plen
			for uint64(docIDToKey.Len()) < docID {
				docIDToKey.Append(nil)
			}
			docIDToKey.Append(kb)
			if plen > 0 {
				slot := partSlab.Len()
				partSlab.Append(pkb)
				docPartSlot[docID] = int32(slot + 1)
			}
			keyMap.Put(kb, docID)
		}
		for uint64(docIDToKey.Len()) <= nextDocID {
			docIDToKey.Append(nil)
		}
		return tableGen, nextDocID, docIDToKey, partSlab, docPartSlot, keyMap, nil
	}
	type exclSpan struct {
		kOff, kLen uint32
		pOff, pLen uint32
	}
	spans := make([]exclSpan, nextDocID+1)
	off = SidecarMapHeaderSize
	for i := uint32(0); i < count; i++ {
		docID := binary.LittleEndian.Uint64(raw[off : off+8])
		off += 8
		klen := uint32(binary.LittleEndian.Uint32(raw[off : off+4]))
		off += 4
		kOff := uint32(off)
		off += int(klen)
		plen := uint32(binary.LittleEndian.Uint32(raw[off : off+4]))
		off += 4
		pOff := uint32(off)
		off += int(plen)
		spans[docID] = exclSpan{kOff: kOff, kLen: klen, pOff: pOff, pLen: plen}
	}
	docIDToKey.Append(nil) // slot 0 is unused (1-based docIDs)
	for docID := uint64(1); docID <= nextDocID; docID++ {
		sp := spans[docID]
		if sp.kLen == 0 {
			docIDToKey.Append(nil)
			continue
		}
		kb := raw[sp.kOff : sp.kOff+sp.kLen]
		docIDToKey.Append(kb)
		if sp.pLen > 0 {
			slot := partSlab.Len()
			partSlab.Append(raw[sp.pOff : sp.pOff+sp.pLen])
			docPartSlot[docID] = int32(slot + 1)
		}
		keyMap.Put(kb, docID)
	}
	return tableGen, nextDocID, docIDToKey, partSlab, docPartSlot, keyMap, nil
}
