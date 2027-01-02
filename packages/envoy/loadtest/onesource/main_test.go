package onesource_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	asServer = "ONESOURCE_TEST_SERVER"
	migrates = "ONESOURCE_TEST_MIGRATION"
	works    = "ONESOURCE_TEST_WORK"

	migrateSays = "ONESOURCE_TEST_MIGRATION_SAYS"
	waitsFor    = "ONESOURCE_TEST_WAITS_FOR"
)

func runs(setting string) {
	sql := os.Getenv(setting)
	if sql == "" {
		return
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("DATABASE_URL"))
	if err == nil {
		_, err = conn.Exec(context.Background(), sql)
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

func TestMain(m *testing.M) {
	if mode := os.Getenv(asServer); mode != "" {
		if len(os.Args) == 2 && (os.Args[1] == "migrate" || os.Args[1] == "versions") {
			if os.Getenv("DISPATCH_SERVER_URL") == "" {
				fmt.Println("DISPATCH_SERVER_URL: required")
				os.Exit(1)
			}
			if os.Args[1] == "migrate" {
				fmt.Println(os.Getenv(migrateSays))
				runs(migrates)
			}
			fmt.Println("versions: schema_migrations records 3 versions: 3 record what this build records of their file, 0 refuse")
			os.Exit(0)
		}
		fmt.Printf("DISPATCH_FILE_SEARCH=%s DISPATCH_VERSION_PASS=%s DISPATCH_TABLE_COPIES=%s\n", os.Getenv("DISPATCH_FILE_SEARCH"), os.Getenv("DISPATCH_VERSION_PASS"), os.Getenv("DISPATCH_TABLE_COPIES"))
		runs(works)
		if mode == "says" {
			fmt.Println(`{"message":"dispatch: version pass deferred"}`)
		}
		looks := 0
		if err := http.ListenAndServe("127.0.0.1:"+os.Getenv("DISPATCH_PORT"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if looks++; looks <= 3 && os.Getenv(waitsFor) != "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, os.Getenv(waitsFor))
			}
		})); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(storetest.Main(m))
}
