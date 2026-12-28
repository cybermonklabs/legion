package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	started := time.Now()
	s, err := store.Open(context.Background(), os.Args[1])
	if err == nil {
		err = s.Migrate(context.Background())
	}
	fmt.Println(time.Since(started).Round(time.Second), err)
}
