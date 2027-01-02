//go:build !linux || !(amd64 || arm64)

package fanouttest

import "errors"

func (h *syncHold) take() error { return errors.ErrUnsupported }
