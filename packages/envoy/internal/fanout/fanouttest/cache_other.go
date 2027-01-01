//go:build !linux

package fanouttest

import (
	"errors"
	"os"
)

func dropCached(*os.File, int64) error { return errors.ErrUnsupported }

func cachedBytes(*os.File, int64, int64) (all, ofOld int64, err error) {
	return 0, 0, errors.ErrUnsupported
}
