package dashboard

import (
	"log"
	"testing"
)

func TestCaptureLogsGivesTheLogPackageItsOutputBack(t *testing.T) {
	output, flags := log.Writer(), log.Flags()
	t.Run("captureLogs", func(t *testing.T) { captureLogs(t) })
	if log.Writer() != output || log.Flags() != flags {
		t.Errorf("after a test that called captureLogs ended, log writes to %T with flags %d; want %T with flags %d", log.Writer(), log.Flags(), output, flags)
	}
}
