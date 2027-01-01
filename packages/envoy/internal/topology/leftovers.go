package topology

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

// ClearLeftover deletes topology.LeftoverStream if remove is set and the stream was never used. line says what
// became of it, and is empty where the hub lacks it.
func ClearLeftover(ctx context.Context, conn Requester, remove bool) (line string, err error) {
	name := named(topology.LeftoverStream, "")
	use, found, err := leftoverUse(ctx, conn)
	switch {
	case err != nil:
		return "", fmt.Errorf("read %s: %w", name, err)
	case !found:
		return "", nil
	case use != "":
		return name + " is a leftover and stays: " + use, nil
	case !remove:
		return name + " is a leftover that was never used: apply deletes it", nil
	}
	err = write(ctx, conn, jsAPI+"STREAM.DELETE."+topology.LeftoverStream, nil)
	eventline.APIErrorCode("ClearLeftover", "STREAM.DELETE", answerCode(err))
	if err != nil {
		return "", fmt.Errorf("delete %s: %w", name, err)
	}
	return "deleted " + name + ": a leftover that was never used", nil
}

func leftoverUse(ctx context.Context, conn Requester) (use string, found bool, err error) {
	stream, found, err := readUse(ctx, conn, "STREAM.INFO", streamInfoSubject(topology.LeftoverStream))
	switch {
	case err != nil || !found:
		return "", false, err
	case stream.State.LastSeq > 0:
		return fmt.Sprintf("messages were stored in it (last_seq %d)", stream.State.LastSeq), true, nil
	}
	reader, found, err := readUse(ctx, conn, "CONSUMER.INFO", consumerInfoSubject(topology.LeftoverStream, topology.LeftoverStreamReader))
	if err != nil {
		return "", false, err
	}
	others := stream.State.Consumers
	if found {
		others--
	}
	switch {
	case reader.NumWaiting > 0:
		return fmt.Sprintf("a program waits on its reader %s (num_waiting %d)", topology.LeftoverStreamReader, reader.NumWaiting), true, nil
	case others > 0:
		return fmt.Sprintf("it has a reader besides %s (consumer_count %d)", topology.LeftoverStreamReader, stream.State.Consumers), true, nil
	}
	return "", true, nil
}

// readUse takes the leader's answer alone: another member can hold lower counts, and a use that they hide would
// be deleted.
func readUse(ctx context.Context, conn Requester, family, subject string) (heldConfig, bool, error) {
	missing := uint16(errCodeStreamNotFound)
	if family == "CONSUMER.INFO" {
		missing = errCodeConsumerNotFound
	}
	held, found, code, err := readConfig(ctx, conn, subject, missing)
	eventline.APIErrorCode("readUse", family, code)
	if code == errCodeStreamNotFound {
		return heldConfig{}, false, nil
	}
	if err != nil || !found {
		return heldConfig{}, false, err
	}
	copies := 1
	if held.Cluster != nil {
		copies += len(held.Cluster.Replicas)
	}
	return held, true, bus.AnsweredByLeader(held.Cluster, copies)
}
