package boardreadpath_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/boardreadpath"
)

// On the board's read path, a
// line that calls into the fact computation is reported (the plant in readLegionBoard, a call of
// legionfacts.ComputeProject; an exported function of metrics; legionfacts.Compute in legion; a
// bare ComputeProject and a bare Compute in legionfacts), and so are a line that adds elapsed time
// to a stored value outside the close, a field of server whose type holds the facts or their
// population (a map of legionfacts.Row, a *metrics.Population, a slice of Row, a struct holding a
// map of Row, an embedded legionfacts.Row under its own name Row), and such a field of a struct
// server embeds, at any depth, under its path from server (a map of legionfacts.Row in
// serverSearchState, a *metrics.Population in the serverInnerState that serverSearchState embeds,
// a map of legionfacts.Row whose package serverMoreState imports as facts, named legionfacts, a
// field of serverMoreState that server's own field of the name shadows, and a field of
// serverSharedState, which server reaches through serverMoreState and again through
// serverOtherState, named by the first path alone). The close's own lines, a length that names no stored fact, a
// method call through a value, a field of a type other than server, a field a comment names the
// facts beside, a field of an embedded struct that holds no fact, the *serverSearchState and
// *server that serverInnerState embeds back, cycles whose fields are reported once, an embedded
// sync.Mutex of another package, a test file of api, the files off the read path
// (legionfacts/facts.go, legion/legiontest), and a close whose length is made in legion/metrics'
// grow.go, which legionfacts reads through its fact, are not.
func TestAFactComputedOnTheReadPathIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), boardreadpath.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/legion",
		"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest",
		"github.com/sjawhar/envoy/internal/dispatch/legion/metrics",
		"github.com/sjawhar/envoy/internal/dispatch/legionfacts")
}

// A close of which no line makes a length of time, in either of its two files, is reported at
// close.go's package clause; a store.go that closes no row at the read's clock at its own; a
// package api with no type server at its first file's; and a server with no field at its type.
func TestAGoneCloseIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "absent"), boardreadpath.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/legion/metrics",
		"github.com/sjawhar/envoy/internal/dispatch/legionfacts")
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "emptyserver"), boardreadpath.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api")
}

// Each file boardreadpath.ReadPathFiles and CloseFiles name is a file of the module, so a file of
// the read path that was moved or deleted fails here rather than leaving the rule nothing to read.
// It reads names, never content.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, file := range append(boardreadpath.ReadPathFiles, boardreadpath.CloseFiles...) {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(file))); err != nil {
			t.Errorf("boardreadpath names %s, which is no file of the module: %v", file, err)
		}
	}
}
