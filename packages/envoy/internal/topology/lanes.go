package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

// ApplyLanes adds to stream, which another owner declares, each of lanes that none of its subjects
// covers, in one update that sends every other key back as the stream's leader holds it. Only a leader
// that has led for settledTerm is trusted with that, as in Apply: until then the error is momentary.
// found is false where the hub lacks the stream, which ApplyLanes does not make.
func ApplyLanes(ctx context.Context, conn Requester, stream string, lanes []string) (changes []Change, found bool, err error) {
	held, subjects, found, err := readSubjects(ctx, conn, stream)
	if err != nil || !found {
		return nil, found, err
	}
	missing := uncovered(subjects, lanes)
	if len(missing) == 0 {
		return nil, true, nil
	}
	if !held.fromSettledLeader() {
		return nil, true, fmt.Errorf("update %s: %w", named(stream, ""), errUnsettledLeader)
	}
	wanted := slices.Concat(subjects, missing)
	config := maps.Clone(held.config)
	var body []byte
	if config["subjects"], err = json.Marshal(wanted); err == nil {
		body, err = json.Marshal(config)
	}
	if err == nil {
		err = write(ctx, conn, streamUpdateSubject(stream), body)
		eventline.APIErrorCode("ApplyLanes", "STREAM.UPDATE", answerCode(err))
	}
	change := Change{Stream: stream, Field: "subjects", From: show(subjects), To: show(wanted)}
	if err != nil {
		return nil, true, unansweredWrite(fmt.Errorf("update %s: %w", named(stream, ""), err), change)
	}
	return []Change{change}, true, nil
}

// CheckLanes names each of lanes that no subject of stream covers, and compares nothing else of it.
// A stream that the hub lacks covers none.
func CheckLanes(ctx context.Context, conn Requester, stream string, lanes []string) ([]Difference, error) {
	_, subjects, _, err := readSubjects(ctx, conn, stream)
	if err != nil {
		return nil, err
	}
	var differences []Difference
	for _, lane := range uncovered(subjects, lanes) {
		differences = append(differences, Difference{Stream: stream, Lane: lane})
	}
	return differences, nil
}

func readSubjects(ctx context.Context, conn Requester, stream string) (heldConfig, []string, bool, error) {
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(stream), errCodeStreamNotFound)
	eventline.APIErrorCode("readSubjects", "STREAM.INFO", code)
	if err != nil {
		return heldConfig{}, nil, false, fmt.Errorf("read %s: %w", named(stream, ""), err)
	}
	if !found {
		return heldConfig{}, nil, false, nil
	}
	config, err := legacyConfig[nats.StreamConfig](held.config)
	if err == nil {
		err = bus.AnsweredByLeader(held.cluster, config.Replicas)
	}
	if err != nil {
		return heldConfig{}, nil, false, fmt.Errorf("read %s: %w", named(stream, ""), err)
	}
	return held, config.Subjects, true, nil
}

func uncovered(subjects, lanes []string) []string {
	var missing []string
	for _, lane := range lanes {
		if !slices.ContainsFunc(slices.Concat(subjects, missing), func(subject string) bool { return bus.SubjectContains(subject, lane) }) {
			missing = append(missing, lane)
		}
	}
	return missing
}
