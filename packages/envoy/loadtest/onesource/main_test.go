package onesource_test

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const asServer = "ONESOURCE_TEST_SERVER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(asServer); mode != "" {
		if mode == "says" {
			fmt.Println(`{"message":"dispatch: version pass deferred"}`)
		}
		if err := http.ListenAndServe("127.0.0.1:"+os.Getenv("DISPATCH_PORT"), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(storetest.Main(m))
}
