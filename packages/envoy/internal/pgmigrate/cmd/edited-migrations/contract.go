package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var contractRelease = regexp.MustCompile(`^legion-envoy-v([0-9]+)\.([0-9]+)\.([0-9]+)$`)

func releaseVersion(tag string) ([3]uint64, error) {
	var version [3]uint64
	parts := contractRelease.FindStringSubmatch(tag)
	if parts == nil {
		return version, fmt.Errorf("%q is not legion-envoy-v<major>.<minor>.<patch>", tag)
	}
	for i := range version {
		n, err := strconv.ParseUint(parts[i+1], 10, 64)
		if err != nil {
			return version, fmt.Errorf("invalid release %q: %w", tag, err)
		}
		version[i] = n
	}
	return version, nil
}

func checkContract(m pgmigrate.Migration, changes []contractstore.Change) []string {
	previous := strings.TrimSpace(os.Getenv("DISPATCH_PREVIOUS_RELEASE_TAG"))
	if previous == "" {
		pins, err := os.ReadFile("packages/envoy/scripts/dispatch-build-pins.txt")
		if err != nil {
			return []string{fmt.Sprintf("%s: read previous-release pins: %v", m.Name, err)}
		}
		for line := range strings.Lines(string(pins)) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "PREVIOUS_RELEASE_TAG="); ok {
				previous = value
			}
		}
	}
	return contractRefusals(m.Name, m.SQL, changes, previous)
}

func contractRefusals(name, sql string, changes []contractstore.Change, previous string) []string {
	var refused []string
	contract := ""
	for line := range strings.Lines(sql) {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "-- squawk-ignore-file") {
			refused = append(refused, name+": -- squawk-ignore-file is not allowed; use a statement-local -- squawk-ignore and, for a contraction, -- contract: legion-envoy-v<version>")
		}
		if value, ok := strings.CutPrefix(text, "-- contract:"); ok {
			value = strings.TrimSpace(value)
			if contract != "" && contract != value {
				refused = append(refused, name+": conflicting contract releases; name one release that stopped using the old schema")
			}
			contract = value
		}
	}
	if len(changes) == 0 {
		return refused
	}
	if contract == "" {
		return append(refused, name+": contraction needs -- contract: legion-envoy-v<version>, naming the release that stopped using the old schema")
	}
	version, err := releaseVersion(contract)
	if err != nil {
		return append(refused, fmt.Sprintf("%s: contract: %v", name, err))
	}
	pinned, err := releaseVersion(previous)
	if err != nil {
		return append(refused, fmt.Sprintf("%s: previous-release pin: %v", name, err))
	}
	for i := range version {
		if version[i] > pinned[i] {
			return append(refused, fmt.Sprintf("%s: contract release %s is newer than pinned previous release %s; release the schema readers first and move its commit and tag together", name, contract, previous))
		}
		if version[i] < pinned[i] {
			break
		}
	}
	return refused
}
