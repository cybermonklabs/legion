package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runCopyDisplayTreeFill(t *testing.T, ctx context.Context, database *store.Store) error {
	if err := texttreefill.RecordBuild(ctx, database.Pool, "copy-test"); err != nil {
		return err
	}
	fillCtx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		texttreefill.Run(fillCtx, database.Pool, storetest.Leases(t, database.Pool), "copy-test", 0)
	}()
	defer func() { stop(); testwait.Receive(t, "the display tree fill to stop", stopped) }()
	return awaitCopyWorkSettled(t, ctx, database, "text_tree_rebuild")
}

func awaitCopyWorkSettled(t *testing.T, ctx context.Context, database *store.Store, name string) error {
	work, ok := bootWorkNamed(name)
	if !ok {
		t.Fatalf("no Work of bootwork.Works is named %s", name)
	}
	var readErr error
	testwait.Until(t, "the copy to owe none of "+name, func() (bool, bool) {
		n, err := work.Owed(ctx, database.Pool)
		readErr = err
		return n == 0 || err != nil, n == 0 || err != nil
	})
	return readErr
}
