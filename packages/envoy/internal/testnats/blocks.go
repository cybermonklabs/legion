//go:build unix

package testnats

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// StreamBlocks is the paths of the message blocks of stream on s, oldest first.
func (s *Server) StreamBlocks(t testing.TB, stream string) []string {
	t.Helper()
	dir := filepath.Join(s.StoreDir(), "jetstream", "$G", "streams", stream, "msgs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list the blocks of %s: %v", stream, err)
	}
	type block struct {
		index int
		path  string
	}
	var blocks []block
	for _, entry := range entries {
		name, isBlock := strings.CutSuffix(entry.Name(), ".blk")
		index, err := strconv.Atoi(name)
		if !isBlock || err != nil {
			continue
		}
		blocks = append(blocks, block{index, filepath.Join(dir, entry.Name())})
	}
	slices.SortFunc(blocks, func(a, b block) int { return a.index - b.index })
	paths := make([]string, len(blocks))
	for i, b := range blocks {
		paths[i] = b.path
	}
	return paths
}

// CloseBlocks takes every permission off each block until the test ends, so a server that loads
// one fails the read that loads it: a stopped server started again has none of them in memory.
// A process that may read any file cannot be refused so, and a test that calls this skips as
// root.
func CloseBlocks(t testing.TB, blocks []string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	for _, block := range blocks {
		if err := os.Chmod(block, 0); err != nil {
			t.Fatalf("take the permissions off %s: %v", block, err)
		}
		t.Cleanup(func() { _ = os.Chmod(block, 0o640) })
		if f, err := os.Open(block); err == nil {
			f.Close()
			t.Fatalf("%s still opens with no permissions: a process that may read any file cannot make the server's load of it fail", block)
		}
	}
}
