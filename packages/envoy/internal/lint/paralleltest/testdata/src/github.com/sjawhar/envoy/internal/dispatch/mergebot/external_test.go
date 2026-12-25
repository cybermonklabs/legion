package mergebot_test

import "testing"

func TestExternalParallel(t *testing.T) {
	t.Parallel()
}

//nolint:paralleltest // it reads the package variable mode.
func TestExternalSerialWithAReason(t *testing.T) {}

func TestExternalSerial(t *testing.T) {} // want `^paralleltest: TestExternalSerial neither calls t\.Parallel\(\)`
