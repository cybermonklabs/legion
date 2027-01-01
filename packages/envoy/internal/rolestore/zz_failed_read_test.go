package rolestore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAFailedReadOfTheLeaderIsAWordOfTheStore(t *testing.T) {
	t.Parallel()
	s := startComingStores(t)
	s.comeAndGo(groupStreams...)
	s.makes(groupStreams...)
	testnats.RespondOn(t, s.admin, "test.failed-read", `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":500,"err_code":10051,"description":"stream store failed to read"}}`)
	for i := range groupStreams {
		s.records[i].Misdirect(0, 1<<30, "test.failed-read")
		s.infos[i].Arm(1 << 30)
	}
	s.reads("where a store fails to read and then falls silent", bothAnswered)
	for i := range groupStreams {
		if s.infos[i].Sent() == 0 {
			t.Errorf("UNKNOWN: the read of store %d ended at the failed read, and asked for no list", i)
		}
	}
}
