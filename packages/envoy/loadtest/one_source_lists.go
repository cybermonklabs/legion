package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func runOneSourceLists(args []string) error {
	fs := newCommandFlagSet("one-source-lists", onesource.ListsSynopsis, onesource.ListsHelp)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := onesource.RunLists(ctx, fs, parseCommandFlags, onesource.Also{Family: familyOfRequest, StillPublic: stillPublic}, args, os.Stdout)
	if unmet := (onesource.Unmet{}); errors.As(err, &unmet) {
		return exitStatusError{status: unmet.Status, err: err}
	}
	return err
}

func familyOfRequest(method, path string) onesource.Route {
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	for _, mount := range workloadMounts() {
		pattern := strings.Split(mount.Pattern, "/")
		if mount.Method != method || len(pattern) != len(parts) {
			continue
		}
		same := true
		for i, part := range pattern {
			same = same && (part == parts[i] || strings.HasPrefix(part, "{") && parts[i] != "")
		}
		if same {
			class := classifyRoute(method, mount.Pattern)
			return onesource.Route{Name: method + " " + mount.Pattern, Family: onesource.FamilyName(string(class.Family), string(class.Kind))}
		}
	}
	return onesource.Route{}
}

func stillPublic(ctx context.Context, address, list string, until time.Time) error {
	database, err := store.Open(ctx, address)
	if err != nil {
		return onesource.Fail("opening the clone", err)
	}
	defer database.Pool.Close()
	source, _, err := readRestoreSource(ctx, database.Pool)
	if err != nil {
		return onesource.Fail("reading what the clone was made from", err)
	}
	if source.Kind == copySourceSeed {
		return nil
	}
	reading, err := readPublicProjects(list, until)
	if err != nil {
		return onesource.ErrListTooOld
	}
	keys, err := unscrubbedProjects(ctx, database.Pool)
	if err != nil {
		return onesource.Fail("the projects of the clone", err)
	}
	closed := slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(reading.Keys, key) })
	if len(closed) > 0 {
		return onesource.NotPublic(len(closed))
	}
	return nil
}
