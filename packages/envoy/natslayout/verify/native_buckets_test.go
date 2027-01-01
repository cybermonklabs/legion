package verify

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func nativePackage(t *testing.T, added string) *types.Package {
	t.Helper()
	dir := filepath.Join(envoyRoot(t), "listenerwire", "native")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	m := &scanModule{fset: token.NewFileSet()}
	var files []*ast.File
	parse := func(name string, source any) {
		file, err := parser.ParseFile(m.fset, name, source, parser.SkipObjectResolution)
		require.NoError(t, err)
		files = append(files, file)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			parse(filepath.Join(dir, entry.Name()), nil)
		}
	}
	if added != "" {
		parse("added.go", "package native\n"+added)
	}
	return m.check("native", files, nil)
}

func bucketsWithNoRow(native *types.Package, l natslayout.Layout) (read, missing []string) {
	var held []string
	for _, a := range l.Accounts {
		if a.JetStream != nil {
			held = append(held, a.JetStream.Streams...)
		}
	}
	for _, name := range native.Scope().Names() {
		c, ok := native.Scope().Lookup(name).(*types.Const)
		if !ok || !strings.HasSuffix(name, "Bucket") || c.Val().Kind() != constant.String {
			continue
		}
		stream := "KV_" + constant.StringVal(c.Val())
		read = append(read, stream)
		if !slices.Contains(held, stream) {
			missing = append(missing, stream)
		}
	}
	return read, missing
}

func TestEveryNativeBucketHasAStoreRow(t *testing.T) {
	t.Parallel()
	l, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
	require.NoError(t, err)
	t.Run("head", func(t *testing.T) {
		read, missing := bucketsWithNoRow(nativePackage(t, ""), l)
		require.Contains(t, read, "KV_envoy_transfers")
		require.NotContains(t, read, "KV_bucket_lost")
		require.Equal(t, []string{"KV_envoy_session_positions"}, missing)
	})
	t.Run("a-new-bucket", func(t *testing.T) {
		_, missing := bucketsWithNoRow(nativePackage(t, `const NewBucket = "envoy_new"`), l)
		require.ElementsMatch(t, []string{"KV_envoy_session_positions", "KV_envoy_new"}, missing)
	})
	t.Run("a-bucket-loss-reason", func(t *testing.T) {
		read, missing := bucketsWithNoRow(nativePackage(t, `const AnotherBucketLost = "another_bucket_lost"`), l)
		require.NotContains(t, read, "KV_another_bucket_lost")
		require.Equal(t, []string{"KV_envoy_session_positions"}, missing)
	})
	t.Run("a-word-that-names-a-bucket", func(t *testing.T) {
		read, missing := bucketsWithNoRow(nativePackage(t, `const GapBucketGone = "bucket_gone"`), l)
		require.NotContains(t, read, "KV_bucket_gone")
		require.Equal(t, []string{"KV_envoy_session_positions"}, missing)
	})
}
