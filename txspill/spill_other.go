//go:build !unix

package txspill

import (
	"errors"
	"os"
)

// Supported reports whether this platform can back a transaction write set
// with a file. Elsewhere the write set stays on the heap.
const Supported = false

// PoisonRetired is unused on non-unix platforms.
var PoisonRetired bool

func mapSpillRegion(*os.File, uint64, int, bool) ([]byte, error) {
	return nil, errors.New("vibedb: transaction spill is not supported on this platform")
}

func retireSpillRegion([]byte) {}

func trimSpillRegion(*os.File, Mapping) error { return nil }

func discardSpillPages([]byte) {}

// DrainSpillAddressPool is a no-op on non-unix platforms.
func DrainSpillAddressPool() error { return nil }
