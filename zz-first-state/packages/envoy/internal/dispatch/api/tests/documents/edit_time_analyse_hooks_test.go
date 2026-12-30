//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func analyseTheShape(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Dedicated(ctx, "edit-time-analyse")
	if err != nil {
		t.Fatalf("connect to analyse the shape: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "vacuum (analyze)"); err != nil {
		t.Fatalf("vacuum and analyse the shape: %v", err)
	}
	fmt.Println("ANALYSED")
}
