//go:build unix

package testnats

import "testing"

const probeLocal = "127.0.0.1:40000"

func tableReads(t *testing.T, reads ...[]clientSocket) func() ([]clientSocket, error) {
	t.Helper()
	return func() ([]clientSocket, error) {
		if len(reads) == 0 {
			t.Fatal("the probe read /proc/net/tcp more often than the test planned")
		}
		next := reads[0]
		reads = reads[1:]
		return next, nil
	}
}

func TestAProbeRowMissingFromOneReadOfTheTableIsReadAgain(t *testing.T) {
	t.Parallel()
	read := tableReads(t,
		[]clientSocket{{local: "127.0.0.1:40001", sendQueue: 8192}},
		[]clientSocket{{local: "127.0.0.1:40001", sendQueue: 8192}, {local: probeLocal, sendQueue: 6144}},
	)
	reported, err := sendQueueReported(read, probeLocal)
	if err != nil || !reported {
		t.Fatalf("a probe row missing from the first read and holding 6144 bytes in the second reads as reported=%t (%v), want the queues reported", reported, err)
	}
}

func TestAProbeRowThatHoldsNoQueueReadsAsUnreported(t *testing.T) {
	t.Parallel()
	reported, err := sendQueueReported(tableReads(t, []clientSocket{{local: probeLocal}}), probeLocal)
	if err != nil || reported {
		t.Fatalf("a probe row with an empty send queue reads as reported=%t (%v), want unreported", reported, err)
	}
}

func TestAProbeRowMissingFromEveryReadIsAnErrorAndNoSkip(t *testing.T) {
	t.Parallel()
	reads := make([][]clientSocket, socketRowReads)
	for i := range reads {
		reads[i] = []clientSocket{{local: "127.0.0.1:40001", sendQueue: 8192}}
	}
	reported, err := sendQueueReported(tableReads(t, reads...), probeLocal)
	if err == nil || reported {
		t.Fatalf("a probe row missing from all %d reads reads as reported=%t (%v), want an error", socketRowReads, reported, err)
	}
}
