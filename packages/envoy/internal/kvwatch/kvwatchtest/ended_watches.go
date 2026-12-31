package kvwatchtest

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// StartEndedWatches starts a relay before target, and returns its address. Each watch of bucket's
// keys made through it delivers its end marker before every key the bucket holds: the relay asks the
// server for the messages stored from then on alone. The server refuses a watch that names the
// revision it starts at.
func StartEndedWatches(t testing.TB, target, bucket string) string {
	t.Helper()
	return testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.CONSUMER.CREATE.KV_"+bucket+".>", func(data []byte) ([]byte, error) {
		var request, config map[string]json.RawMessage
		if err := json.Unmarshal(data, &request); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(request["config"], &config); err != nil {
			return nil, err
		}
		config["deliver_policy"] = json.RawMessage(`"new"`)
		rewritten, err := json.Marshal(config)
		if err != nil {
			return nil, err
		}
		request["config"] = rewritten
		return json.Marshal(request)
	}).URL()
}
