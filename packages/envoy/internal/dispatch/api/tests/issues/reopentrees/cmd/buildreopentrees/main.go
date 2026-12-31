//go:build testhooks

// Command buildreopentrees files the issue trees of TestAnAgentsReopenOfAClosedChildIsRefused through
// the API on the PostgreSQL server of the fixture action (bazel/postgres/pg_filled_snapshot.sh), and
// leaves them there as the template reopentrees.TemplateName, their rows written to the file that
// reopentrees.RowsOutEnv names (reopentrees.BuildFixture). DISPATCH_TEST_DATABASE_URL names the
// server, and DISPATCH_TEST_BAZEL_TEMPLATE=1 has storetest clone the snapshot's template.
//
// The testserver helpers take a *testing.T, so it runs BuildFixture as the one test of a test main
// (testing.Main) under the decorators and access log of the API tests' (testserver.RunTests), with a
// timeout, so a hang fails the action rather than holding it.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/tests/issues/reopentrees"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: buildreopentrees (DISPATCH_TEST_DATABASE_URL and "+reopentrees.RowsOutEnv+" set)")
		os.Exit(2)
	}
	testing.Init()
	for name, value := range map[string]string{"test.v": "true", "test.timeout": "10m"} {
		if err := flag.Set(name, value); err != nil {
			fmt.Fprintf(os.Stderr, "buildreopentrees: set -%s: %v\n", name, err)
			os.Exit(2)
		}
	}
	flag.Parse()
	accesslog.SetOutput(io.Discard)
	storetest.SetDefaultDecorators(asof.Decorate, apitest.PanicOnARefusalAtACut)
	os.Exit(storetest.Run(func() int {
		// testing.Main exits with the test's result; the database it made is the template by then.
		testing.Main(func(string, string) (bool, error) { return true, nil },
			[]testing.InternalTest{{Name: "TestBuildTheReopenAuthorityTrees", F: reopentrees.BuildFixture}}, nil, nil)
		return 1
	}))
}
