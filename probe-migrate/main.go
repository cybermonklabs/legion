package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	database, err := store.Open(context.Background(), os.Getenv("DSN_MADE"))
	if err == nil {
		err = database.Migrate(context.Background())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "dispatch-migrate:", err)
		os.Exit(1)
	}
}
