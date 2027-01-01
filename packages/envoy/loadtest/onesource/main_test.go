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
		if len(os.Args) == 2 && (os.Args[1] == "migrate" || os.Args[1] == "versions") {
			if os.Getenv("DISPATCH_SERVER_URL") == "" {
				fmt.Println("DISPATCH_SERVER_URL: required")
				os.Exit(1)
			}
			fmt.Println("versions: schema_migrations records 3 versions: 3 record what this build records of their file, 0 refuse")
			os.Exit(0)
		}
		fmt.Printf("DISPATCH_FILE_SEARCH=%s DISPATCH_VERSION_PASS=%s\n", os.Getenv("DISPATCH_FILE_SEARCH"), os.Getenv("DISPATCH_VERSION_PASS"))
		if mode == "says" {
			fmt.Println(`{"message":"dispatch: version pass deferred"}`)
		}
		if err := http.ListenAndServe("127.0.0.1:"+os.Getenv("DISPATCH_PORT"), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(storetest.Main(m))
}
