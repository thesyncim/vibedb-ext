package windowkernel

import (
	"github.com/thesyncim/vibedb-ext/qcell"

	"math"

	"github.com/thesyncim/vibejson/x/byteview"
)

const windowPayloadReserveQuantum int64 = 64 << 10

type windowOutputWriter struct {
	dst             *qcell.Spool
	frame           *qcell.IntermediateBudget
	cancel          *qcell.CancelFlag
	baseCharge      int64
	payload         int64
	reservedPayload int64
	initialCap      int
	// local, when non-nil, captures payload-bearing cells into a worker-owned
	// pointer-free (noscan) buffer so parallel partition workers never race on
	// dst slab allocation or frame budget counters.
	local *windowLocalBuf
}

func windowInitialDataHint(rows, functions int) int {
	if rows <= 0 || functions <= 0 {
		return 0
	}
	cells := qcell.SaturatedProduct(int64(rows), int64(functions))
	est := qcell.SaturatedProduct(cells, 4)
	if est > windowPayloadReserveQuantum {
		return int(windowPayloadReserveQuantum)
	}
	return int(est)
}

func (w *windowOutputWriter) reservePayload(additional int64) error {
	if additional < 0 {
		return errWindowSize
	}
	if additional == 0 {
		return nil
	}
	nextPayload := qcell.SaturatedBytes(w.payload, additional)
	if nextPayload == math.MaxInt64 || nextPayload > int64(math.MaxInt) ||
		qcell.SaturatedBytes(w.baseCharge, nextPayload) == math.MaxInt64 {
		return errWindowSize
	}
	if nextPayload <= w.reservedPayload {
		w.payload = nextPayload
		return nil
	}
	deficit := nextPayload - w.reservedPayload
	grant := deficit
	if grant < windowPayloadReserveQuantum {
		grant = windowPayloadReserveQuantum
	}
	if w.frame.Limit() >= 0 {
		rem := w.frame.Remaining()
		if deficit > rem {
			grant = deficit
		} else if grant > rem {
			grant = rem
		}
	}
	if err := w.frame.Reserve("window result", grant); err != nil {
		return err
	}
	w.reservedPayload += grant
	w.payload = nextPayload
	return nil
}

func (w *windowOutputWriter) remainingBudget() int64 {
	if w.frame == nil || w.frame.Limit() < 0 {
		return -1
	}
	slack := w.reservedPayload - w.payload
	rem := w.frame.Remaining()
	return qcell.SaturatedBytes(slack, rem)
}

func (w *windowOutputWriter) allocSpan(need int) (slabID, off uint32, dst []byte) {
	return w.dst.AllocGrowHintSpan(need, w.initialCap, w.remainingBudget())
}

// commitSpoolCell reserves payload space and writes a finalized payload cell
// into w.dst at (column, row). Shared by serial writes and parallel commit.
func (w *windowOutputWriter) commitSpoolCell(
	column, row int,
	kind qcell.Kind,
	flags uint8,
	ival int64,
	rawSrc, extSrc []byte,
) error {
	if err := w.reservePayload(int64(len(rawSrc)) + int64(len(extSrc))); err != nil {
		return err
	}
	s := w.dst
	slabID, off, raw := w.allocSpan(len(rawSrc))
	copy(raw, rawSrc)
	sc := s.MakeCell(kind, len(raw) != 0, slabID, off, uint32(len(raw)))
	sc.Flags |= flags
	if len(extSrc) != 0 {
		dSlab, dOff, decoded := w.allocSpan(len(extSrc))
		copy(decoded, extSrc)
		sc.Ival = s.AddExtString(dSlab, dOff, uint32(len(decoded)))
	} else {
		sc.Ival = ival
	}
	s.Columns[column].Cells[row] = sc
	return nil
}

func (w *windowOutputWriter) writePayloadRaw(
	column, row int,
	kind qcell.Kind,
	flags uint8,
	ival int64,
	rawLen int,
	extSrc []byte,
	fillRaw func(raw []byte) error,
) error {
	s := w.dst
	if w.local != nil {
		b := w.local
		if uint64(len(b.payload))+uint64(rawLen)+uint64(len(extSrc)) > math.MaxUint32 {
			return errWindowSize
		}
		off := uint32(len(b.payload))
		b.payload = growByteSlice(b.payload, rawLen)
		raw := b.payload[off : off+uint32(rawLen)]
		if err := fillRaw(raw); err != nil {
			return err
		}
		patch := windowLocalPatch{
			row:    uint32(row),
			off:    off,
			length: uint32(len(raw)),
			ival:   ival,
			column: uint16(column),
			kind:   kind,
			flags:  flags,
		}
		if len(extSrc) != 0 {
			dOff := uint32(len(b.payload))
			b.payload = growByteSlice(b.payload, len(extSrc))
			decoded := b.payload[dOff : dOff+uint32(len(extSrc))]
			if err := qcell.CopyBytesCancelable(decoded, extSrc, w.cancel); err != nil {
				return err
			}
			patch.flags |= windowLocalPatchHasExt
			b.ext = append(b.ext, windowLocalExtPatch{
				patchIdx: uint32(len(b.patches)),
				dOff:     dOff,
				dLen:     uint32(len(decoded)),
			})
		}
		b.patches = append(b.patches, patch)
		return nil
	}
	if err := w.reservePayload(int64(rawLen) + int64(len(extSrc))); err != nil {
		return err
	}
	slabID, off, raw := w.allocSpan(rawLen)
	if err := fillRaw(raw); err != nil {
		return err
	}
	sc := s.MakeCell(kind, len(raw) != 0, slabID, off, uint32(len(raw)))
	sc.Flags |= flags
	if len(extSrc) != 0 {
		dSlab, dOff, decoded := w.allocSpan(len(extSrc))
		if err := qcell.CopyBytesCancelable(decoded, extSrc, w.cancel); err != nil {
			return err
		}
		sc.Ival = s.AddExtString(dSlab, dOff, uint32(len(decoded)))
	} else {
		sc.Ival = ival
	}
	s.Columns[column].Cells[row] = sc
	return nil
}

func (w *windowOutputWriter) writePayloadCell(
	column, row int,
	kind qcell.Kind,
	flags uint8,
	ival int64,
	rawSrc, extSrc []byte,
	cancelCopy bool,
) error {
	if w.local == nil && !cancelCopy {
		return w.commitSpoolCell(column, row, kind, flags, ival, rawSrc, extSrc)
	}
	return w.writePayloadRaw(column, row, kind, flags, ival, len(rawSrc), extSrc, func(raw []byte) error {
		if cancelCopy {
			return qcell.CopyBytesCancelable(raw, rawSrc, w.cancel)
		}
		copy(raw, rawSrc)
		return nil
	})
}

func (w *windowOutputWriter) writeEncodedString(column, row int, text string) error {
	encoded, escaped, err := qcell.EncodedStringBytesCancelable(text, w.cancel)
	if err != nil {
		return err
	}
	if encoded == math.MaxInt {
		return errWindowSize
	}
	var extSrc []byte
	if escaped && len(text) != 0 {
		if len(text) > math.MaxInt-encoded {
			return errWindowSize
		}
		extSrc = byteview.Bytes(text)
	}
	var flags uint8
	if !escaped && encoded >= 2 {
		flags |= byte(1 << 6)
	}
	return w.writePayloadRaw(column, row, qcell.KindString, flags, 0, encoded, extSrc, func(raw []byte) error {
		return qcell.EncodeJSONStringInto(raw, text, escaped, w.cancel)
	})
}

func (w *windowOutputWriter) put(column, row int, cell qcell.Cell) error {
	if w.local != nil && (column > math.MaxUint16 || uint64(row) > math.MaxUint32) {
		return errWindowSize
	}
	col := w.dst.Columns[column].Cells
	if cell.Kind == qcell.KindNull && cell.Flag&qcell.CellMissing != 0 {
		col[row] = qcell.MissingSpoolCell()
		return nil
	}
	if len(cell.Raw) == 0 {
		switch cell.Kind {
		case qcell.KindNull:
			col[row] = qcell.MissingSpoolCell()
			return nil
		case qcell.KindBool:
			sc := qcell.SpoolCell{Flags: uint8(qcell.KindBool), SlabID: qcell.SpoolSlabNone, Ival: -1}
			if cell.Bool {
				sc.Flags |= byte(1 << 3)
			}
			col[row] = sc
			return nil
		case qcell.KindNumber:
			need := qcell.EncodedCellJSONBytes(cell)
			var written []byte
			if w.local != nil {
				b := w.local
				if uint64(len(b.payload))+uint64(need) > math.MaxUint32 {
					return errWindowSize
				}
				off := uint32(len(b.payload))
				b.payload = growByteSlice(b.payload, need)
				dst := b.payload[off : off+uint32(need)]
				written = cell.AppendJSON(dst[:0])
				if len(written) != need {
					return w.dst.SizingError(0)
				}
				var flags uint8
				var ival int64
				if integer, ok := cell.Int64(); ok {
					flags |= byte(1 << 4)
					ival = integer
				} else if packed, ok := qcell.PackCompactDecimal(written); ok {
					flags |= byte(1 << 3)
					ival = packed
				}
				b.patches = append(b.patches, windowLocalPatch{
					row: uint32(row), off: off, length: uint32(need),
					ival: ival, column: uint16(column), kind: qcell.KindNumber, flags: flags,
				})
				return nil
			}
			if err := w.reservePayload(int64(need)); err != nil {
				return err
			}
			slabID, off, dst := w.allocSpan(need)
			written = cell.AppendJSON(dst[:0])
			if len(written) != need {
				return w.dst.SizingError(0)
			}
			sc := w.dst.MakeCell(qcell.KindNumber, need != 0, slabID, off, uint32(need))
			if integer, ok := cell.Int64(); ok {
				sc.Flags |= byte(1 << 4)
				sc.Ival = integer
			} else if packed, ok := qcell.PackCompactDecimal(written); ok {
				sc.Flags |= byte(1 << 3)
				sc.Ival = packed
			}
			col[row] = sc
			return nil
		case qcell.KindString:
			text := cell.Text
			return w.writeEncodedString(column, row, text)
		default:
			col[row] = qcell.SpoolCell{Flags: uint8(qcell.KindContainer), SlabID: qcell.SpoolSlabNone, Ival: -1}
			return nil
		}
	}

	if cell.Kind == qcell.KindString {
		escaped, err := qcell.JSONStringEscapedCancelable(cell.Raw, w.cancel)
		if err != nil {
			return err
		}
		needsDecoded := escaped || len(cell.Raw) < 2
		var flags uint8
		var extSrc []byte
		if !needsDecoded {
			flags |= byte(1 << 6)
		} else {
			text := cell.Text
			if len(text) > math.MaxInt-len(cell.Raw) {
				return errWindowSize
			}
			if len(text) != 0 {
				extSrc = byteview.Bytes(text)
			}
		}
		return w.writePayloadCell(column, row, qcell.KindString, flags, 0, cell.Raw, extSrc, true)
	}

	var kind qcell.Kind
	var flags uint8
	var ival int64
	switch cell.Kind {
	case qcell.KindNull:
		kind = qcell.KindNull
	case qcell.KindBool:
		kind = qcell.KindBool
		if cell.Bool {
			flags |= byte(1 << 3)
		}
	case qcell.KindNumber:
		kind = qcell.KindNumber
		if integer, ok := cell.Int64(); ok {
			flags |= byte(1 << 4)
			ival = integer
		} else if packed, ok := qcell.PackCompactDecimal(cell.Raw); ok {
			flags |= byte(1 << 3)
			ival = packed
		}
	default:
		kind = qcell.KindContainer
	}
	return w.writePayloadCell(column, row, kind, flags, ival, cell.Raw, nil, true)
}
