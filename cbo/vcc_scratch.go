package cbo

import (
	"encoding/binary"

	"github.com/thesyncim/vibecodec/vdf1"
	"github.com/thesyncim/vibedb-corpus/postings"
)

// VCC1Scratch holds caller-owned reusable scratch for zero-alloc VFD1
// predicate evaluation over a determinant dictionary BSI1 index.
type VCC1Scratch struct {
	excBuf   []byte
	dict     postings.DictBSIScratch
	matchIDs []int64
}

// FilterVFD1EqViaDictAInto evaluates WHERE colB = target directly over
// determinant dictA's VBD1 BSI1 index and VDF1's sparse exception list without
// decoding colB rows. Allocates 0 B/op, 0 allocs/op warm.
func FilterVFD1EqViaDictAInto(
	dst []byte,
	vfd *vdf1.View,
	dictA *postings.DictBSIView,
	target []byte,
	mask *postings.RoaringView,
	sc *VCC1Scratch,
) ([]byte, error) {
	if vfd == nil || dictA == nil || vfd.CardB() == 0 || vfd.Rows() == 0 {
		return postings.EmptyVRP1Into(dst), nil
	}
	if sc == nil {
		sc = &VCC1Scratch{}
	}
	targetCode, found := vfd.LookupB(target)
	if !found {
		return postings.EmptyVRP1Into(dst), nil
	}
	tCode := uint32(targetCode)

	sc.matchIDs = sc.matchIDs[:0]
	cardA := uint32(vfd.CardA())
	for ca := uint32(0); ca < cardA; ca++ {
		if vfd.MappedCode(int(ca)) == tCode {
			sc.matchIDs = append(sc.matchIDs, int64(ca))
		}
	}
	excCount := vfd.ExceptionCount()
	excLen := excCount * 8
	if cap(sc.excBuf) < excLen {
		sc.excBuf = make([]byte, excLen)
	}
	excRaw := sc.excBuf[:excLen]
	for i := range excCount {
		rowID, codeB := vfd.ExceptionAt(i)
		off := i * 8
		binary.LittleEndian.PutUint32(excRaw[off:off+4], rowID)
		binary.LittleEndian.PutUint32(excRaw[off+4:off+8], codeB)
	}
	return dictA.FilterIDsWithExceptionsInto(dst, uint32(vfd.Rows()), sc.matchIDs, tCode, excRaw, mask, &sc.dict)
}
