package registry_test

import (
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// The bridge a map's TypeScript pass runs installs its TypeScript from the Bun install cache this
// target declares (the carry_typescript tool names the test's copy of it in BUN_INSTALL_CACHE_DIR)
// with no registry: every request Bun makes goes to a proxy that closes each connection it takes,
// and the bridge's `bun install --frozen-lockfile` into an empty cache directory opens none,
// finishes, and its bridge parses.
func TestBridgeInstallsFromTheDeclaredCacheOffline(t *testing.T) {
	testrepo.RequireBun(t)
	if os.Getenv("BUN_INSTALL_CACHE_DIR") == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("BUN_INSTALL_CACHE_DIR is unset under Bazel: the target names the carry_typescript tool, which sets it")
		}
		t.Skip("BUN_INSTALL_CACHE_DIR is unset: this test installs from the cache the carry_typescript tool of its Bazel target names there")
	}
	// os.UserCacheDir, where the bridge looks for its install, reads XDG_CACHE_HOME on Linux and
	// HOME on macOS: an empty one of the test's own holds none, so the install runs.
	home := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("HOME", home)
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	var connections atomic.Int32
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_ = conn.Close()
		}
	}()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(name, "http://"+proxy.Addr().String())
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	b, release, err := tsbridge.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	parsed, err := b.Parse(t.Context(), []tsbridge.File{{Path: "a.ts", Source: []byte("import \"./a\";\n")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 1 || len(parsed[0].Specifiers) != 1 {
		t.Fatalf("the bridge of the offline install answered %+v, want one file with one specifier", parsed)
	}
	if n := connections.Load(); n != 0 {
		t.Errorf("the install opened %d connections to the proxy, want none", n)
	}
}
