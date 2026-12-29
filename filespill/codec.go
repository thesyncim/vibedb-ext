package filespill

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/thesyncim/vibejson/x/byteview"
)

// AppendBytes appends a uvarint-length-prefixed byte slice to dst.
func AppendBytes(dst, b []byte) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

// AppendString appends a uvarint-length-prefixed string to dst.
func AppendString(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

// WriteFrame writes a framed record whose first 4 bytes are reserved for the
// little-endian uint32 payload length.
func WriteFrame(w *bufio.Writer, buf []byte) error {
	payloadLen := len(buf) - 4
	if payloadLen < 0 {
		return fmt.Errorf("%w: frame shorter than 4-byte header", ErrCorrupt)
	}
	if uint64(payloadLen) > uint64(^uint32(0)) {
		return ErrFrameTooLarge
	}
	binary.LittleEndian.PutUint32(buf[:4], uint32(payloadLen))
	_, err := w.Write(buf)
	return err
}

// FrameReader sequentially reads length-prefixed frames from a run file with
// fail-closed header and length validation. Returned slices borrow internal
// storage and are invalidated by the next ReadFrame call.
type FrameReader struct {
	r         *bufio.Reader
	remaining int64
	hdr       [4]byte
	buf       []byte
}

// OpenFrameReader validates the 4-byte magic header on f and returns a
// FrameReader buffered with bufSize bytes (defaults to 64 KiB when <= 0).
func OpenFrameReader(f *os.File, wantMagic [4]byte, bufSize int) (FrameReader, error) {
	info, err := f.Stat()
	if err != nil {
		return FrameReader{}, err
	}
	if bufSize <= 0 {
		bufSize = 64 << 10
	}
	fr := FrameReader{
		r:         bufio.NewReaderSize(f, bufSize),
		remaining: info.Size(),
	}
	if fr.remaining < 4 {
		return FrameReader{}, fmt.Errorf("%w: truncated spill header", ErrCorrupt)
	}
	var magic [4]byte
	if _, err := io.ReadFull(fr.r, magic[:]); err != nil {
		return FrameReader{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if magic != wantMagic {
		return FrameReader{}, fmt.Errorf("%w: invalid spill stream header", ErrCorrupt)
	}
	fr.remaining -= 4
	return fr, nil
}

// OpenRunFile opens path and validates its 4-byte magic header. On error, the
// opened file is closed before returning.
func OpenRunFile(path string, wantMagic [4]byte, bufSize int) (*os.File, FrameReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, FrameReader{}, err
	}
	fr, err := OpenFrameReader(f, wantMagic, bufSize)
	if err != nil {
		_ = f.Close()
		return nil, FrameReader{}, err
	}
	return f, fr, nil
}

// ReadFrame returns the next frame payload or io.EOF at stream end.
func (fr *FrameReader) ReadFrame() ([]byte, error) {
	_, err := io.ReadFull(fr.r, fr.hdr[:])
	if err == io.EOF {
		return nil, io.EOF
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	fr.remaining -= 4
	frameLen := int64(binary.LittleEndian.Uint32(fr.hdr[:]))
	if frameLen > fr.remaining || frameLen > int64(math.MaxInt) {
		return nil, fmt.Errorf(
			"%w: frame length %d exceeds remaining %d bytes",
			ErrCorrupt, frameLen, fr.remaining,
		)
	}
	n := int(frameLen)
	if cap(fr.buf) < n {
		size := n
		if n < 1024 {
			size = (n + 63) &^ 63
		}
		fr.buf = make([]byte, n, size)
	} else {
		fr.buf = fr.buf[:n]
	}
	if _, err := io.ReadFull(fr.r, fr.buf); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	fr.remaining -= frameLen
	return fr.buf, nil
}

// Decoder reads sequential binary fields from one framed spill record with
// fail-closed bounds validation.
type Decoder struct {
	b   []byte
	pos int
}

// NewDecoder returns a Decoder positioned at the start of frame.
func NewDecoder(frame []byte) Decoder {
	return Decoder{b: frame}
}

// Remaining returns unread bytes left in the frame.
func (d *Decoder) Remaining() int { return len(d.b) - d.pos }

// ReadByte reads a single byte.
func (d *Decoder) ReadByte() (byte, error) {
	if d.pos >= len(d.b) {
		return 0, fmt.Errorf("%w: unexpected end of spill record", ErrCorrupt)
	}
	v := d.b[d.pos]
	d.pos++
	return v, nil
}

// ReadUvarint reads an unsigned LEB128 varint.
func (d *Decoder) ReadUvarint() (uint64, error) {
	v, n := binary.Uvarint(d.b[d.pos:])
	if n <= 0 {
		return 0, fmt.Errorf("%w: invalid uvarint in spill record", ErrCorrupt)
	}
	d.pos += n
	return v, nil
}

// ReadVarint reads a zigzag-encoded signed varint.
func (d *Decoder) ReadVarint() (int64, error) {
	v, n := binary.Varint(d.b[d.pos:])
	if n <= 0 {
		return 0, fmt.Errorf("%w: invalid varint in spill record", ErrCorrupt)
	}
	d.pos += n
	return v, nil
}

// ReadBytes reads a uvarint-length-prefixed byte slice borrowing the frame.
func (d *Decoder) ReadBytes() ([]byte, error) {
	length, err := d.ReadUvarint()
	if err != nil {
		return nil, err
	}
	rem := uint64(len(d.b) - d.pos)
	if length > rem {
		return nil, fmt.Errorf("%w: truncated byte slice in spill record", ErrCorrupt)
	}
	if length == 0 {
		return nil, nil
	}
	start := d.pos
	end := d.pos + int(length)
	d.pos = end
	return d.b[start:end:end], nil
}

// ReadString reads a uvarint-length-prefixed string borrowing the frame.
func (d *Decoder) ReadString() (string, error) {
	b, err := d.ReadBytes()
	if err != nil || len(b) == 0 {
		return "", err
	}
	return byteview.String(b), nil
}

// ReadNonNegInt reads a signed varint validated to fit in a non-negative int.
func (d *Decoder) ReadNonNegInt(label string) (int, error) {
	v, err := d.ReadVarint()
	if err != nil {
		return 0, err
	}
	if v < 0 || int64(int(v)) != v {
		return 0, fmt.Errorf("%w: negative %s", ErrCorrupt, label)
	}
	return int(v), nil
}

// ExpectCount returns ErrCorrupt if got != want.
func ExpectCount(got, want uint64, label string) error {
	if got != want {
		return fmt.Errorf("%w: %s has %d entries, want %d", ErrCorrupt, label, got, want)
	}
	return nil
}

// TakeSpan carves a slice of length n from *tail, allocating a new backing
// chunk of at least max(n, size) when remaining capacity is insufficient.
func TakeSpan[T any](tail *[]T, n, size int) []T {
	if n == 0 {
		return nil
	}
	if len(*tail) < n {
		*tail = make([]T, max(n, size))
	}
	out := (*tail)[:n:n]
	*tail = (*tail)[n:]
	return out
}
