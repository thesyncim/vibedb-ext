//go:build !windows

package rbac

import (
	"errors"
	"os"

	"github.com/thesyncim/vibekit/pageio"
)

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := pageio.DataSync(dir)
	closeErr := dir.Close()
	return errors.Join(syncErr, closeErr)
}
