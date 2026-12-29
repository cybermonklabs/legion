package kvwatchtest

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// UnreadKeys stands between a client and its NATS server, and has the leader of one bucket's stream
// answer a read of a key's newest message "no message found" while it still lists the key, as a leader
// does that cannot open the block that holds the message. It asks the server for a key the bucket never
// held in place of the named one, so the answer is the server's own.
type UnreadKeys struct {
	relay  *testnats.UnansweredRelay
	prefix string
	mu     sync.Mutex
	unread map[string]int
	reads  map[string]int
	before func(key string, read int)
}

const neverHeldKey = "kvwatchtest.never.held"

// StartUnreadKeys starts the relay before target for the reads of bucket.
func StartUnreadKeys(t testing.TB, target, bucket string) *UnreadKeys {
	t.Helper()
	u := &UnreadKeys{prefix: "$KV." + bucket + ".", unread: map[string]int{}, reads: map[string]int{}}
	u.relay = testnats.StartPublishRewriteRelayOn(t, target, "$JS.API.STREAM.MSG.GET.KV_"+bucket, u.rewrite)
	return u
}

// URL is the address of the relay.
func (u *UnreadKeys) URL() string { return u.relay.URL() }

// Miss has the next reads of key find no message; a negative count is every read, and 0 is none.
func (u *UnreadKeys) Miss(key string, reads int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.unread[key] = reads
}

// Before runs hook before each read of a key's newest message, with how many the key had before it
// since Before.
func (u *UnreadKeys) Before(hook func(key string, read int)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.before = hook
	clear(u.reads)
}

func (u *UnreadKeys) rewrite(data []byte) ([]byte, error) {
	var request struct {
		Seq     uint64 `json:"seq,omitempty"`
		LastFor string `json:"last_by_subj,omitempty"`
		NextFor string `json:"next_by_subj,omitempty"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, err
	}
	key, ofBucket := strings.CutPrefix(request.LastFor, u.prefix)
	if !ofBucket {
		return data, nil
	}
	u.mu.Lock()
	read, left, before := u.reads[key], u.unread[key], u.before
	u.reads[key]++
	if left > 0 {
		u.unread[key]--
	}
	u.mu.Unlock()
	if before != nil {
		before(key, read)
	}
	if left == 0 {
		return data, nil
	}
	request.LastFor = u.prefix + neverHeldKey
	return json.Marshal(request)
}
