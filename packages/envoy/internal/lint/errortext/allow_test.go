package errortext

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// Each file the allow list names is a file of the module, so an entry whose file was moved or
// deleted fails here: the rule reports a stale entry only in a file it reads. It reads names,
// never content.
func TestEveryAllowedFileIsAFileOfTheModule(t *testing.T) {
	t.Parallel()
	files := make(map[string]bool)
	for entry := range allowedOwnErrors {
		files[entry.file] = true
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		linttest.RequireFiles(t, "errortext's allow list", "internal/dispatch/"+file)
	}
}
