package storeaudit_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

const bucketsCreate = "envoy-infra buckets create"

var missingStore = regexp.MustCompile(`([A-Za-z0-9_-]+) is missing, and `)

func copied(store string) bool {
	return slices.Contains(bus.CopiedBuckets(), strings.TrimPrefix(store, "KV_"))
}

func missingStores(line string) []string {
	var stores []string
	if strings.Contains(line, bucketsCreate) {
		for _, bucket := range bus.CopiedBuckets() {
			if strings.Contains(line, bucket) {
				stores = append(stores, "KV_"+bucket)
			}
		}
	}
	for _, match := range missingStore.FindAllStringSubmatch(line, -1) {
		if strings.Contains(line, bus.MissingStore(match[1], true, false, nil).Error()) {
			stores = append(stores, match[1])
		}
	}
	slices.Sort(stores)
	return slices.Compact(stores)
}

func (p process) problems(r run, got record) []string {
	problems := slices.Clone(got.Faults)
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	for i, start := range got.Starts {
		for _, w := range start.Writes {
			add("start %d wrote a store, seen by the %s: %s (%s)", i+1, w.Source, w.Request, w.Evidence)
		}
		if !start.Served || start.Exited || len(start.Unready) > 0 {
			add("start %d served %t, ended by itself %t with code %d, failed readiness reads %q", i+1, start.Served, start.Exited, start.ExitCode, start.Unready)
		}
	}
	for _, event := range got.Events {
		if len(event.Steps) == 0 || event.Failed != "" {
			add("the event %s failed: %s (its steps: %q)", event.Event, event.Failed, event.Steps)
		}
	}
	if counted := got.counted(); len(counted) < p.floor {
		add("the process asked for %d stores that the hub holds, fewer than %d: %v", len(counted), p.floor, counted)
	}
	return problems
}

func (p process) unnamed(r run, got record) []string {
	return slices.DeleteFunc(got.asked(), func(store string) bool {
		return slices.Contains(got.Held, store) || slices.ContainsFunc(got.Starts, func(start start) bool { return start.naming(store).Lines > 0 })
	})
}
