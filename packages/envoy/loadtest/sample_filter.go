package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

func sampleFilterFields(kind string) ([]string, error) {
	switch kind {
	case "chat":
		return stubChatSampleFields, nil
	case "gateway":
		return stubGatewaySampleFields, nil
	case "broker", "identity", "file-store":
		return stubRequestLineFields, nil
	case "embed":
		return append(slices.Clone(stubRequestLineFields), "search_shape"), nil
	case "legion":
		return stubLegionSampleFields, nil
	case "merge-window":
		return stubMergeWindowSampleFields, nil
	default:
		return nil, fmt.Errorf("-kind %q is not chat, gateway, broker, merge-window, identity, legion, file-store or embed", kind)
	}
}

func isRequestSampleKind(kind string) bool {
	switch kind {
	case "broker", "identity", "file-store", "embed":
		return true
	default:
		return false
	}
}

func sampleFilterRequired(kind string, fields []string, present map[string]bool) error {
	for _, field := range fields {
		if kind == "legion" && field == "error" {
			continue
		}
		if !present[field] {
			return fmt.Errorf("missing required field %s", field)
		}
	}
	return nil
}

func filterStandInSample(kind, path string) (stubSample, error) {
	keep, err := sampleFilterFields(kind)
	if err != nil {
		return stubSample{}, err
	}
	sample, err := readStubSample(path)
	if err != nil {
		return stubSample{}, fmt.Errorf("-sample: %w", err)
	}
	for i, raw := range sample.Lines {
		present := make(map[string]bool, len(keep))
		switch {
		case kind == "merge-window":
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
				return stubSample{}, fmt.Errorf("line %d is not a JSON object", i+1)
			}
			for field := range fields {
				if !slices.Contains(keep, field) {
					delete(fields, field)
					continue
				}
				present[field] = true
			}
			sample.Lines[i], err = json.Marshal(fields)
		case isRequestSampleKind(kind):
			fields, parseErr := parseStubRequestLineFields(raw, keep, true)
			if parseErr != nil {
				return stubSample{}, fmt.Errorf("line %d has malformed request fields", i+1)
			}
			for _, field := range fields {
				present[field.Key] = true
			}
			sample.Lines[i], err = json.Marshal(renderLineFields(fields))
		default:
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return stubSample{}, fmt.Errorf("line %d is not a text line", i+1)
			}
			fields, parseErr := parseTextLineFields(text)
			if parseErr != nil {
				return stubSample{}, fmt.Errorf("line %d has malformed text fields", i+1)
			}
			seen := make(map[string]bool, len(fields))
			kept := fields[:0]
			for _, field := range fields {
				if seen[field.Key] {
					return stubSample{}, fmt.Errorf("line %d repeats field %s", i+1, field.Key)
				}
				seen[field.Key] = true
				if !slices.Contains(keep, field.Key) {
					continue
				}
				present[field.Key] = true
				if kind == "legion" && field.Key == "ok" && field.Value != "true" && field.Value != "false" {
					return stubSample{}, fmt.Errorf("line %d has a non-boolean ok field", i+1)
				}
				if kind == "legion" && field.Key == "error" && field.Value != "" {
					if strings.HasPrefix(field.Value, stubLegionRecordFailure) {
						field.Value = stubLegionRecordFailure + "failure details withheld"
					} else {
						field.Value = "daemon read failed; details withheld"
					}
				}
				kept = append(kept, field)
			}
			sample.Lines[i], err = json.Marshal(renderLineFields(kept))
		}
		if err != nil {
			return stubSample{}, fmt.Errorf("line %d could not be encoded: %w", i+1, err)
		}
		if err := sampleFilterRequired(kind, keep, present); err != nil {
			return stubSample{}, fmt.Errorf("line %d: %w", i+1, err)
		}
	}
	switch kind {
	case "chat":
		_, _, err = stubChatSample(sample)
	case "gateway":
		_, _, err = stubGatewaySample(sample)
	case "broker":
		_, _, err = stubBrokerSample(sample)
	case "merge-window":
		_, _, err = stubMergeWindowSample(sample)
	case "identity":
		_, _, err = stubIdentitySample(sample)
	case "legion":
		_, _, _, err = stubLegionSample(sample)
	case "file-store":
		_, _, err = stubFileStoreSample(sample)
	case "embed":
		_, _, err = stubEmbedSample(sample)
	}
	if err != nil {
		if isRequestSampleKind(kind) {
			return stubSample{}, errors.New("-sample: request lines fail the stand-in's checks")
		}
		return stubSample{}, fmt.Errorf("-sample: %w", err)
	}
	return sample, nil
}

func runSampleFilter(args []string) error {
	fs := newCommandFlagSet("sample-filter", "", "")
	kind := fs.String("kind", "", "stand-in sample kind: chat, gateway, broker, merge-window, identity, legion, file-store or embed")
	path := fs.String("sample", "", "sample JSON file, at most 1 MiB; sanitized JSON is written to stdout")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen sample-filter -kind <kind> -sample <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Keep only the fields the stand-in reads, preserving the sample's day, window, source, line order and timing.")
		_, _ = fmt.Fprintln(fs.Output(), "Broker, identity, file-store and embed lines accept JSON objects, JSON strings containing JSON, or legacy text strings.")
		_, _ = fmt.Fprintln(fs.Output(), "Those request lines are normalized to text strings with msg; other sample kinds keep their existing formats.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *path == "" {
		return errors.New("-sample is required: the sample to filter before it enters the run")
	}
	sample, err := filterStandInSample(*kind, *path)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(sample)
}
