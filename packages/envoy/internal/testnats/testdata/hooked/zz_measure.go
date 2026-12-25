// Forced-order hooks, shared by every hooked nats-server version. packages/envoy/scripts/forced-order.sh
// adds this file to the server package of a copy of the module, beside the version's
// zz_measure_write.go and server.patch, which puts the calls into the server's own code. Not part
// of nats-server: MeasureHook is nil unless a test of internal/testnats's hooks.go sets it, and
// every call below then returns at once.
package server

import (
	"encoding/json"
	"sync/atomic"
	"time"
)

// MeasureEvent is one instrumented point inside the server.
type MeasureEvent struct {
	// Point names the instrumented point, which may have a constant in hooks.go.
	Point string
	// Gen is the consumer file store's generation, one per ConsumerStore call; 0 if none.
	Gen uint64
	// Name is the consumer's name, at a file store point and at meta.apply.
	Name string
	// Store is the stream's store directory at a file store point, and the server's own store
	// directory (Options.StoreDir) at a server point.
	Store string
	// Path is the file or directory involved at a file store point. At api.worker it says
	// whether the request was served from the queue ("queued") or in its client's read loop
	// ("inline"): v2.10.29 serves a request from a client of the server itself in that client's
	// read loop, and queues only one that came over a route, a gateway or a leafnode.
	Path string
	// State is the encoded consumer state involved (the bytes being written), if any.
	State []byte
	// Seq is the sequence involved, if any: at stream.apply, the stream sequence the entry stores;
	// at stream.signal, the stream sequence of the stored message whose signal the stream is about to
	// hand its consumers; at ack.process and ack.processed, the stream sequence parsed from the
	// acknowledgement's reply subject (streamSeqFromReply).
	Seq uint64
	// Err is the error result, if any.
	Err error
	// Server is the server's name, at a server point.
	Server string
	// ServerID is the server's ID at server.shutdown and server.down: nats-server makes a new one
	// at each start, so it names one run of a server where its name and its store do not.
	ServerID string
	// Account is the account's name, at a server point.
	Account string
	// Subject is the request's subject at api.worker and the message's subject at client.publish,
	// stream.apply and stream.signal. At ack.process and ack.processed, it is the reply subject
	// the consumer delivered the message with, which names the consumer and the sequences.
	Subject string
	// Stream is the stream's name at stream.apply, stream.signal, ack.process, ack.processed,
	// meta.apply, msgget.timeSelected and the duplicate-window points (dedupe.reset, dedupe.purged).
	Stream string
	// Client is the publishing connection's name at client.publish, and Kind its kind (CLIENT,
	// JETSTREAM, SYSTEM, ACCOUNT).
	Client string
	Kind   string
	// Recovering is set at stream.apply and meta.apply while the server replays its log at start.
	Recovering bool
	// Group is a Raft group's name: at meta.apply the group the assignment gives the consumer, and
	// at vote.request the group whose copy on Server is about to judge a vote request.
	Group string
	// Window is the duplicate window the duplicate-window points read: at dedupe.reset the one
	// being replaced, which a purge running there measures the remembered ids against, and at
	// dedupe.purged the one the purge did measure them against. NewWindow is the window the
	// update will store, at dedupe.reset alone.
	Window, NewWindow time.Duration
	// Remembered is the number of duplicate ids the stream still remembers at dedupe.purged.
	Remembered int
}

// MeasureHook is called synchronously at each instrumented point. A hook that blocks holds
// the calling goroutine at that point, with whatever locks the original code holds there.
var MeasureHook atomic.Pointer[func(*MeasureEvent)]

var measureGen atomic.Uint64

func measure(ev *MeasureEvent) {
	if h := MeasureHook.Load(); h != nil {
		(*h)(ev)
	}
}

// MeasureDecodeConsumerState decodes an o.dat state file with the server's own decoder.
func MeasureDecodeConsumerState(buf []byte) (*ConsumerState, error) {
	return decodeConsumerState(buf)
}

// MeasureCampaign has each Raft group of s but the JetStream meta group that is a follower, knows
// no leader and whose peer ID is the least of its group's start a vote at a campaign's timeout
// (Campaign, 100 to 800 ms), rather than at the end of its election timeout (4 to 9 s), and
// answers how many groups it started. A group a server recovers at its start waits out that
// election timeout before its first vote, where one an assignment creates campaigns at once: a
// test that restarts every member of a cluster calls this on each member, so their recovered
// groups elect a leader as new groups do. One peer of a group campaigns, the same one on whichever
// member it is called, so two calls do not split the group's vote. A group with a leader, or with
// a vote under way, is left as it is, and a group that is behind its log puts its vote off as any
// campaign of it does. The meta group is MeasureCampaignMeta's.
func (s *Server) MeasureCampaign() int {
	s.rnMu.RLock()
	nodes := make([]RaftNode, 0, len(s.raftNodes))
	for _, n := range s.raftNodes {
		nodes = append(nodes, n)
	}
	s.rnMu.RUnlock()
	started := 0
	for _, n := range nodes {
		if n.Group() == defaultMetaGroupName || n.State() != Follower || n.GroupLeader() != noLeader {
			continue
		}
		first := n.ID()
		for _, p := range n.Peers() {
			first = min(first, p.ID)
		}
		if first == n.ID() && n.Campaign() == nil {
			started++
		}
	}
	return started
}

// MeasureCampaignMeta has s's copy of the JetStream meta group, while it knows no leader and does
// not lead it, start a vote at a campaign's timeout (Campaign, 100 to 800 ms), as a follower or as
// a candidate whose vote has not been won, and answers whether it started one. The members of a
// new cluster each campaign as their JetStream starts, before the others run, and each round that
// no candidate wins waits out an election timeout (4 to 9 s): a candidate of a meta group whose
// logs are empty wins only with every member's vote (runAsCandidate). Called on one member once
// every member routes to every other, its vote reaches them all, and a member of a lower term
// grants it. The group is read under the JetStream lock, as MeasureStepDownMeta reads it.
func (s *Server) MeasureCampaignMeta() bool {
	js, cc := s.getJetStreamCluster()
	if js == nil || cc == nil {
		return false
	}
	js.mu.RLock()
	meta := cc.meta
	js.mu.RUnlock()
	if meta == nil || meta.State() == Leader || meta.GroupLeader() != noLeader {
		return false
	}
	return meta.Campaign() == nil
}

// MeasureObserveConsumer puts s's copy of consumer's Raft group, on stream in account, into
// observer mode, as nats-server puts every group of a server in lame duck (transferRaftLeaders),
// and answers whether s held a copy that does not lead the group; a copy that leads it is left as
// it is. An observer starts no vote, neither when its election timeout ends (switchToCandidate) nor
// when the leader hands it the group as it steps down (processAppendEntry's EntryLeaderTransfer),
// so it goes on naming that leader after the leader has deleted its own copy while no other copy of
// the group starts a vote: a vote request of a later term clears an observer's leader too
// (processVoteRequest). The lookups are JetStreamStepdownConsumer's.
func (s *Server) MeasureObserveConsumer(account, stream, consumer string) bool {
	acc, err := s.LookupAccount(account)
	if err != nil {
		return false
	}
	mset, err := acc.lookupStream(stream)
	if err != nil {
		return false
	}
	n := mset.lookupConsumer(consumer).raftNode()
	if n == nil || n.Leader() {
		return false
	}
	n.SetObserver(true)
	return true
}

// MeasureStepDownMeta has s, while it leads the JetStream meta group, hand the group to the member
// whose node name is preferred (Server.NodeName), as $JS.API.META.LEADER.STEPDOWN with a preferred
// server does (jsLeaderStepDownRequest), without the system account's connection that request
// needs. It answers the step down's error: errNotLeader when s does not lead the group. A preferred
// member the leader does not hear from is passed over for another (raft StepDown). The group is read
// under the JetStream lock, as jsLeaderStepDownRequest reads it, since a shutdown clears it under
// that lock (shutdownJetStream).
func (s *Server) MeasureStepDownMeta(preferred string) error {
	js, cc := s.getJetStreamCluster()
	if js == nil || cc == nil {
		return errNotLeader
	}
	js.mu.RLock()
	meta := cc.meta
	js.mu.RUnlock()
	if meta == nil {
		return errNotLeader
	}
	return meta.StepDown(preferred)
}

func (o *consumerFileStore) mev(point string, buf []byte, seq uint64, err error) *MeasureEvent {
	var store string
	if o.fs != nil {
		store = o.fs.fcfg.StoreDir
	}
	return &MeasureEvent{Point: point, Gen: o.mgen, Name: o.name, Store: store, Path: o.ifn, State: buf, Seq: seq, Err: err}
}

// measureAPI reports a JetStream API request the server has taken and not yet served, with the
// account that sent it, which the request's Nats-Request-Info header names as the API's handlers
// read it: the account the request reached the API in is the system account's.
func measureAPI(s *Server, c *client, rmsg []byte, subject, how, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	var account string
	hdr, _ := c.msgParts(rmsg)
	if raw := sliceHeader(ClientInfoHdr, hdr); len(raw) > 0 {
		var ci ClientInfo
		if json.Unmarshal(raw, &ci) == nil {
			account = ci.Account
		}
	}
	measure(&MeasureEvent{Point: point, Server: s.Name(), Store: s.getOpts().StoreDir, Account: account, Subject: subject, Path: how})
}

// measurePublish reports a publish that passed its permission checks and is not yet matched
// against any subscription.
func measurePublish(c *client, acc *Account, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	s := c.srv
	measure(&MeasureEvent{Point: point, Server: s.Name(), Store: s.getOpts().StoreDir, Account: acc.Name,
		Subject: string(c.pa.subject), Client: c.opts.Name, Kind: c.kindString()})
}

// measureApply reports one committed stream entry its server is about to store (stream.apply)
// or one stored message whose signal its stream is about to hand its consumers (stream.signal,
// in signalConsumersLoop, with recovering false).
func measureApply(s *Server, mset *stream, subject string, seq uint64, recovering bool, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	measure(&MeasureEvent{Point: point, Server: s.Name(), Store: s.getOpts().StoreDir, Account: mset.accName(),
		Stream: mset.name(), Subject: subject, Seq: seq, Recovering: recovering})
}

// measureAck reports an acknowledgement the consumer took from its ack queue and is about to
// apply (ack.process, in processInboundAcks), and the same acknowledgement once processAck has
// returned (ack.processed), whatever applying it did: a nak of a sequence the consumer holds no
// delivery of is dropped there as surely as one it puts on its redelivery queue.
func measureAck(s *Server, mset *stream, o *consumer, subject, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	measure(&MeasureEvent{Point: point, Server: s.Name(), Store: s.getOpts().StoreDir, Account: mset.accName(),
		Stream: mset.name(), Subject: subject, Seq: o.streamSeqFromReply(subject)})
}

// measureMeta reports one consumer assignment the meta layer is about to apply on this server
// (applyMetaEntries), before the server creates or updates the consumer it assigns.
func measureMeta(s *Server, ca *consumerAssignment, recovering bool, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	var group string
	if ca.Group != nil {
		group = ca.Group.Name
	}
	measure(&MeasureEvent{Point: point, Server: s.Name(), Store: s.getOpts().StoreDir, Account: ca.Client.serviceAccount(),
		Stream: ca.Stream, Name: ca.Name, Group: group, Recovering: recovering})
}

// measureVote reports a vote request that this server's copy of Raft group n is about to judge
// (processVoteRequest), in the group's own goroutine and before it takes the group's lock: a hold
// here keeps that copy from granting the vote, and from judging any later request of the group,
// while every other goroutine of the server goes on. It names the group alone: a test takes the
// group of a consumer from that consumer's meta.apply.
func measureVote(n *raft, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	measure(&MeasureEvent{Point: point, Server: n.s.Name(), Store: n.s.getOpts().StoreDir, Account: n.accName, Group: n.group})
}

// measureServer reports a point of the server's own life: server.shutdown when its Shutdown
// begins, before it stops anything, and server.down once every goroutine it waits for has ended.
// v2.10.29 can report server.shutdown more than once for one run, from concurrent Shutdown calls,
// and a late report can follow server.down: the run's ID is what lets the harness ignore it.
func measureServer(s *Server, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	measure(&MeasureEvent{Point: point, Server: s.Name(), ServerID: s.ID(), Store: s.getOpts().StoreDir})
}

// measureSendQ reports the client of s's Raft send queue registered with the account
// SystemAccount answered (sendq.registered), naming that account, "" for none: a client with no
// account delivers nothing, so every Raft message s sends then goes nowhere.
func measureSendQ(s *Server, c *client, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	var account string
	if c.acc != nil {
		account = c.acc.Name
	}
	measure(&MeasureEvent{Point: point, Server: s.Name(), Store: s.getOpts().StoreDir, Account: account})
}
