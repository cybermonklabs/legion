package tools

import (
	"context"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// WarmGolangci runs golangci-lint over every package of every Go module of the tree at root, the
// commit env.Head, as Run runs it on a side: the same installed binary (golangciInstall), the same
// go list and golangci-lint calls (golangciCalls, golangciInventory, golangciRunCall) with the
// same GOWORK and GOFLAGS, and the tree's own configuration. It keeps no finding. What it leaves
// is golangci-lint's analysis cache and the Go build cache, which .github/workflows/ci-caches.yaml
// fills on main and the quality job restores: golangci-lint keys its analysis by each package's
// module-relative files, and golangciGoFlags keeps the Go builds' keys free of the tree's path,
// so a report's base and head trees at other paths read what this run wrote for each package they
// share with it. A package golangci-lint cannot type-check is an error, as it is a side's.
func WarmGolangci(ctx context.Context, env run.Env, root string) error {
	side := run.Side{Name: "head", Root: root}
	modules, err := golangciModules(ctx, env, side.Name, env.Head)
	if err != nil {
		return err
	}
	var units []string
	for _, module := range slices.Sorted(maps.Keys(modules)) {
		units = append(units, golangciWhole(module))
	}
	calls, err := golangciCalls(ctx, env, side, units)
	if err != nil {
		return err
	}
	if calls, _, err = golangciInventory(ctx, root, nil, calls); err != nil {
		return err
	}
	bin, err := golangciInstall(ctx, env)
	if err != nil {
		return err
	}
	config := filepath.Join(root, golangciConfig)
	for _, call := range calls {
		start := time.Now()
		findings, err := golangciRunCall(ctx, env, bin, config, root, call)
		if err != nil {
			return err
		}
		log.Printf("quality: golangci-lint read %s %v in %s and found %d findings, which warm keeps none of", call.Module, call.Patterns, time.Since(start).Round(time.Second), len(findings))
	}
	return nil
}
