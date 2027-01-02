package topology

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// ClearLeftover deletes topology.LeftoverStream if remove is set and the stream was never used. It takes the
// leader's answers alone: another member can hold lower counts, and a use that they hide would be deleted. line
// says what became of the stream, and is empty where the hub lacks it.
func ClearLeftover(ctx context.Context, conn Requester, remove bool) (line string, err error) {
	name := named(topology.LeftoverStream, "")
	use, found, err := leftoverUse(ctx, conn)
	switch {
	case err != nil:
		return "", err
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
	stream, config, found, err := readStream(ctx, conn, topology.LeftoverStream)
	switch {
	case err != nil || !found:
		return "", false, err
	case config.Name != topology.LeftoverStream:
		return "", false, fmt.Errorf("read %s: %w: it is about %q", named(topology.LeftoverStream, ""), bus.ErrOtherAnswer, config.Name)
	case stream.State.LastSeq > 0:
		return fmt.Sprintf("messages were stored in it (last_seq %d)", stream.State.LastSeq), true, nil
	}
	reader, found, code, err := readConfig(ctx, conn, consumerInfoSubject(topology.LeftoverStream, topology.LeftoverStreamReader), errCodeConsumerNotFound)
	eventline.APIErrorCode("leftoverUse", "CONSUMER.INFO", code)
	if err == nil && found {
		err = bus.AnsweredByLeader(reader.Cluster, config.Replicas)
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", named(topology.LeftoverStream, topology.LeftoverStreamReader), err)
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
