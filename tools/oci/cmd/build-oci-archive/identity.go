package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/oci/internal/process"
)

// identityKeys are the keys of identity.json, each a string, which the repository rule that writes
// it takes from the invocation's environment.
var identityKeys = []string{"SOURCE_DATE_EPOCH", "DISPATCH_BUILD", "LEGION_ID_DOCKER_SERVER", "LEGION_ID_BUILDX", "LEGION_ID_BUILDKIT"}

// runtimeNames are the builder's identities that tools/runtimeids measures, in the order it is asked
// for them; identity.json holds each as LEGION_ID_<name>.
var runtimeNames = []string{"DOCKER_SERVER", "BUILDX", "BUILDKIT"}

var (
	// An epoch is seconds since 1970 in ASCII digits.
	epochValue = regexp.MustCompile(`^[0-9]+$`)
	// A build marker is a full commit, or the publishing form <commit>.<run id>.<attempt>.
	buildValue = regexp.MustCompile(`^[0-9a-f]{40}(\.[0-9]+\.[0-9]+)?$`)
	// An identity is what tools/runtimeids prints for one name.
	identityValue = regexp.MustCompile(`^v1:sha256:[0-9a-f]{64}$`)
)

// identity is identity.json's values by key.
type identity map[string]string

// readIdentity reads identity.json at path and holds each value to its form. An error names the
// key, never a value: the values come from the invocation's environment.
func readIdentity(path string) (identity, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	values, err := stringObject(data)
	if err != nil {
		return nil, fmt.Errorf("identity.json %s %w", path, err)
	}
	for key := range values {
		if !slices.Contains(identityKeys, key) {
			return nil, fmt.Errorf("identity.json %s holds the key %q, which is none of %s", path, key, strings.Join(identityKeys, ", "))
		}
	}
	for _, key := range identityKeys {
		value, ok := values[key]
		var form *regexp.Regexp
		switch key {
		case "SOURCE_DATE_EPOCH":
			form = epochValue
		case "DISPATCH_BUILD":
			form = buildValue
		default:
			form = identityValue
		}
		switch {
		case !ok:
			return nil, fmt.Errorf("identity.json %s has no %s", path, key)
		case value == "":
			return nil, fmt.Errorf("identity.json %s holds an empty %s", path, key)
		case !form.MatchString(value):
			return nil, fmt.Errorf("identity.json %s holds a malformed %s", path, key)
		}
	}
	return values, nil
}

// stringObject decodes data as one JSON object whose every value is a string. It refuses a key the
// object holds twice, of which encoding/json would keep the last.
func stringObject(data []byte) (map[string]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("is no JSON object")
	}
	values := map[string]string{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, errors.New("is no JSON object")
		}
		if _, ok := values[key]; ok {
			return nil, fmt.Errorf("holds %s twice", key)
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("holds a %s that is no string", key)
		}
		values[key] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("is no JSON object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("holds more than one JSON value")
	}
	return values, nil
}

// requireMeasured runs runtimeids with the builder selected, as the job measured it before Bazel
// wrote identity.json, and refuses each of the builder's identities that differs from id's. It
// names each such identity and prints no value.
func requireMeasured(ctx context.Context, dir, runtimeids, builder string, id identity) error {
	output, err := process.Output(ctx, dir, []string{"BUILDX_BUILDER=" + builder}, runtimeids, runtimeNames...)
	if err != nil {
		return fmt.Errorf("measure the builder %s: %w", builder, err)
	}
	measured := map[string]string{}
	for i, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		name, prefixed := strings.CutPrefix(key, "LEGION_ID_")
		if !ok || !prefixed || !slices.Contains(runtimeNames, name) {
			return fmt.Errorf("runtimeids printed a line %d that is no LEGION_ID_<NAME>=<value> for one of %s", i+1, strings.Join(runtimeNames, ", "))
		}
		if _, ok := measured[key]; ok {
			return fmt.Errorf("runtimeids printed %s twice", key)
		}
		measured[key] = value
	}
	var drifted []string
	for _, name := range runtimeNames {
		key := "LEGION_ID_" + name
		value, ok := measured[key]
		if !ok {
			return fmt.Errorf("runtimeids measured no %s", key)
		}
		if value != id[key] {
			drifted = append(drifted, key)
		}
	}
	if len(drifted) > 0 {
		return fmt.Errorf("the builder %s is not the one identity.json was measured from: runtimeids measures another %s now", builder, strings.Join(drifted, " and "))
	}
	return nil
}
