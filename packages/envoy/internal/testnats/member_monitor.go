package testnats

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// memberStreams is a server's monitoring answer (/jsz?accounts=true&streams=true) as far as
// MemberStreamLastSeq reads it: each account's streams, each with the state of that server's own
// copy.
type memberStreams struct {
	Accounts []struct {
		Streams []struct {
			Name  string `json:"name"`
			State struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		} `json:"stream_detail"`
	} `json:"account_details"`
}

// MemberStreamLastSeq returns the last sequence in this server's own copy of stream.
// monitorURL is the full monitoring base URL, as returned by Server.MonitorURL or HubProcess.MonitorURL.
// A JetStream API read of a replicated stream is answered by the stream's leader.
// Only a member's own monitoring endpoint reports how far that member's copy has applied.
// The refill rig (internal/testnats/cmd/refillrig) reads its cluster's members through this function.
// The rig's own HTTP calls are to the listener alone, each held to listenerwire.
func MemberStreamLastSeq(client *http.Client, monitorURL, stream string) (uint64, error) {
	response, err := client.Get(monitorURL + "/jsz?accounts=true&streams=true")
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("member monitor %s answered %d", monitorURL, response.StatusCode)
	}
	var reads memberStreams
	if err := json.NewDecoder(response.Body).Decode(&reads); err != nil {
		return 0, err
	}
	for _, account := range reads.Accounts {
		for _, member := range account.Streams {
			if member.Name == stream {
				return member.State.LastSeq, nil
			}
		}
	}
	return 0, fmt.Errorf("member monitor %s lists no copy of %s", monitorURL, stream)
}
