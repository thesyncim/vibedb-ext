//go:build !darwin && !linux

package txspill

import (
	"errors"
	"os"
)

// PunchSpill reports that this platform cannot deallocate a file range; a
// stage then keeps its space until it is removed.
func PunchSpill(*os.File, uint64, uint64) error {
	return errors.ErrUnsupported
}
