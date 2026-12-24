package githubapi

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if *contractOutput != "" {
		if err := os.WriteFile(*contractOutput, renderContract(), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(storetest.Main(m))
}
