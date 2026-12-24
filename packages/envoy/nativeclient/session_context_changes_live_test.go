//go:build natslive

package nativeclient_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// The change cases of libs-v-merged-view-go on the live rig (session_live_test.go). The first test
// registers through the real catch-up service: the proxy loses the answer of a part and of the
// commit, and holds each manifest back while the test deletes the topic text or staged authority
// part the service then misses, so the service itself refuses text_missing and authority_missing.
// The second stands in for the service on the canonical wire for the answers the library cannot
// make the real one give: a bare answer that names another change, and bad_request.

// largeRegistration is a token whose authority spans three parts, and 256 topics, each
// contracts.SubjectMaxBytes long and made of the character JSON escapes to two bytes.
func largeRegistration(t *testing.T) (native.TokenAnswer, []string, [][]byte) {
	t.Helper()
	token := liveToken
	token.Projects = make([]string, 45000)
	for i := range token.Projects {
		token.Projects[i] = fmt.Sprintf("P%09d", i)
	}
	authority, err := listenerwire.EncodeCatchupAuthorityParts(liveSession, token.Scope, token.ReadOnly, token.Projects)
	if err != nil || len(authority) != 3 {
		t.Fatalf("the registration's authority has %d parts (%v), want three", len(authority), err)
	}
	topics := make([]string, listenerwire.CatchupTopicsMax)
	for i := range topics {
		prefix := fmt.Sprintf("notifications.%03d.", i)
		topics[i] = prefix + strings.Repeat(`"`, contracts.SubjectMaxBytes-len(prefix))
	}
	return token, topics, authority
}

// forgetChangeKey deletes the key subject of envoy_context_records as collection does, a delete
// marker conditional on the key's last revision, and returns the marker's revision.
func forgetChangeKey(t *testing.T, r *liveRig, subject string) uint64 {
	t.Helper()
	client := &bus.Client{Conn: r.operator.Conn()}
	msg, err := client.LastBySubject(testwait.Context(t), catchuptest.ContextRecordsStream, subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	marker := bus.SubjectWrite{Subject: subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	seq, err := client.PublishIfLastSubjectSequence(testwait.Context(t), catchuptest.ContextRecordsStream, marker, "", msg.Sequence)
	if err != nil {
		t.Fatalf("delete %s: %v", subject, err)
	}
	r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream, 3, seq)
	return seq
}

// changeWire is every request the session sent on subject, failing t on one past
// native.ContextPartRequestMaxBytes, one that is neither a part request nor a manifest, one under
// a change id that changes does not hold, and one under a change id of changes that follows one
// under a later change id of changes.
func changeWire(t *testing.T, tap *wireTap, subject string, changes ...string) []wireMessage {
	t.Helper()
	sent := sentOn(tap.carried.all(), subject)
	latest := 0
	for _, msg := range sent {
		if len(msg.body) > native.ContextPartRequestMaxBytes {
			t.Fatalf("the session sent a change request of %d bytes, past %d", len(msg.body), native.ContextPartRequestMaxBytes)
		}
		var got string
		if part, err := native.DecodeContextPartRequest(msg.body); err == nil {
			got = part.Change
		} else if manifest, err := native.DecodeContextManifest(msg.body); err == nil {
			got = manifest.Change
		} else {
			t.Fatalf("the large registration sent a request that is neither a part nor its manifest: %.120q", msg.body)
		}
		i := slices.Index(changes, got)
		if i < latest {
			t.Fatalf("an attempt of the registration went under change %s, want one of %q in that order", got, changes[latest:])
		}
		latest = i
	}
	return sent
}

// changeOf is the change id of a part request or a manifest, "" for any other body.
func changeOf(body []byte) string {
	if p, err := native.DecodeContextPartRequest(body); err == nil {
		return p.Change
	}
	if m, err := native.DecodeContextManifest(body); err == nil {
		return m.Change
	}
	return ""
}

// changesOn is each change id of sent, in the order it first went.
func changesOn(sent []wireMessage) []string {
	var ids []string
	for _, m := range sent {
		if id := changeOf(m.body); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// underChange is each of sent under change id change.
func underChange(sent []wireMessage, change string) []wireMessage {
	var out []wireMessage
	for _, m := range sent {
		if changeOf(m.body) == change {
			out = append(out, m)
		}
	}
	return out
}

// held reports whether w has held a message back.
func held(w *testnats.Withheld) bool {
	select {
	case <-w.Held():
		return true
	default:
		return false
	}
}

// libs-v-merged-view-go, change cases, on the real catch-up service: a registration of 256
// topics of the largest size and an authority of three parts goes as part requests of at most
// 524,288 bytes with its manifest last. The context has no head, so the service answers that
// registration with a challenge, and the registration that acknowledges it goes as part requests
// again under a change id of its own. The answer of that registration's first part is lost, and its
// retry sends that part again. The service refuses its manifest
// text_missing and then authority_missing, as the test deleted a topic text and then a staged
// authority part, and each time the session stores every text and part again and sends the
// manifest again; the answer of the commit is lost, and the retry is answered from the
// registration it committed, which the service holds once. Every attempt of a registration keeps
// its change id, the late answers on the lost inboxes are dropped, and read_seq reaches the
// mailbox's tail under that one registration. Then one-topic changes each go as one canonical
// request and commit, and the real service's too_many_topics refusal and its restricted_lane and
// private_subject 400 answers each end a follow. Catches: a session that sends the whole change as
// one request (the server or the service refuses it for size), one that draws a new change id on
// a retry, and one that takes text_missing or authority_missing as final, which never registers.
func TestLibsVMergedViewChangesALargeRegistrationRecoversOnTheRealService(t *testing.T) {
	t.Parallel()
	token, topics, authority := largeRegistration(t)
	r := newLiveRigForToken(t, token, true)
	tail := r.store(1)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	subject := serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)
	tailHeld := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx), "")
	endedManifest := proxy.Withhold(subject, `"kind":"registration"`)
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Token, cfg.Topics = token, topics
		tap.on(cfg)
	})
	stuck := func() {
		t.Helper()
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountRequestUnsent || c.Reason == nativeclient.CountRefusal {
				t.Fatalf("the registration did not go on: %s: %s", c.Reason, c.Detail)
			}
		}
	}
	// The context has no head, so its tail check and the first registration's manifest would each
	// be answered with a challenge, and the registration that acknowledges it goes under a change
	// id of its own. The proxy holds both, and the clock stays, so no retry goes; once the manifest
	// is held nothing else is in flight on subject, and the next request there is the acknowledging
	// registration's first part, which the case follows.
	testwait.Until(t, "the first registration's manifest held back", func() (struct{}, bool) {
		stuck()
		return struct{}{}, held(endedManifest)
	})
	_, endedRaw := endedManifest.Request()
	ended, err := native.DecodeContextManifest(endedRaw)
	if err != nil || ended.Acknowledges != nil {
		t.Fatalf("the first registration's manifest is %+v (%v), want one that acknowledges nothing", ended, err)
	}
	first := ended.Change
	firstHeld := proxy.Withhold(subject, "")
	manifestHeld := proxy.Withhold(subject, `"acknowledges"`)
	endedManifest.Release()
	r.until("the acknowledging registration's first part held back", func() bool {
		stuck()
		return held(firstHeld)
	})
	tailHeld.Release()
	firstReply, firstBody := firstHeld.Request()
	part, err := native.DecodeContextPartRequest(firstBody)
	if err != nil || part.Change == first {
		t.Fatalf("after the challenge the session sent %+v (%d bytes, %v), want the first part of a registration under a change id other than %s", part, len(firstBody), err, first)
	}
	change := part.Change
	// wire is every request of the acknowledging registration, which went after every one of the
	// first registration's.
	wire := func() []wireMessage {
		t.Helper()
		stuck()
		return underChange(changeWire(t, tap, subject, first, change), change)
	}
	await := func(what string, holds func([]wireMessage) bool) {
		t.Helper()
		r.until(what, func() bool { return holds(wire()) })
	}

	lostPart := proxy.WithholdServerMessage(firstReply, "")
	firstHeld.Release()
	await("the first part's answer lost", func([]wireMessage) bool { return held(lostPart) })
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	await("the first part sent again", func(sent []wireMessage) bool { return len(sent) >= 2 })
	if sent := wire(); !bytes.Equal(sent[0].body, sent[1].body) || sent[0].reply == sent[1].reply {
		t.Fatal("the retry after the lost part answer is not the same part on a reply inbox of its own")
	}

	for _, word := range []string{native.ContextRefusalTextMissing, native.ContextRefusalAuthorityMissing} {
		await("the manifest before "+word, func([]wireMessage) bool { return held(manifestHeld) })
		_, raw := manifestHeld.Request()
		manifest, err := native.DecodeContextManifest(raw)
		if err != nil || manifest.Kind != native.ContextChangeRegistration || manifest.Parts != uint64(len(authority)) || len(manifest.Topics) != len(topics) {
			t.Fatalf("the registration's manifest is %+v (%v), want a registration of %d topics and %d parts", manifest, err, len(topics), len(authority))
		}
		var key string
		if word == native.ContextRefusalTextMissing {
			digest, err := native.TopicDigest(topics[0])
			if err != nil {
				t.Fatal(err)
			}
			key, err = native.ContextTopicKeySubject(liveSession, r.ctx, digest)
			if err != nil {
				t.Fatal(err)
			}
		} else if key, err = native.ContextStagedKeySubject(liveSession, r.ctx, change, 1); err != nil {
			t.Fatal(err)
		}
		deleted := forgetChangeKey(t, r, key)
		next := proxy.Withhold(subject, `"kind":"registration"`)
		manifestHeld.Release()
		await("the manifest sent again after "+word, func([]wireMessage) bool { return held(next) })
		refused := false
		for _, msg := range messagesOf(tap.carried.all(), false) {
			if ref, err := native.DecodeContextRefusal(msg.body); err == nil && ref.Change == change && ref.Refused == word {
				refused = true
			}
		}
		if !refused {
			t.Fatalf("the real service gave the session no %s refusal", word)
		}
		stored, err := (&bus.Client{Conn: r.operator.Conn()}).LastBySubject(testwait.Context(t), catchuptest.ContextRecordsStream, key)
		if err != nil || stored.Sequence <= deleted || len(stored.Header["KV-Operation"]) > 0 || len(stored.Data) == 0 {
			t.Fatalf("after %s the key %s holds %+v (%v), want its value stored again", word, key, stored, err)
		}
		manifestHeld = next
	}

	commitReply, _ := manifestHeld.Request()
	lostCommit := proxy.WithholdServerMessage(commitReply, "")
	manifestHeld.Release()
	await("the commit's answer lost", func([]wireMessage) bool { return held(lostCommit) })
	committed := r.writer.Head(liveSession, r.ctx)
	if committed.Value == nil || committed.Value.Registration.ContextRetirementPair == nil || committed.Value.Registration.ID != change {
		t.Fatalf("the service holds %+v after the lost commit answer, want the registration of change %s", committed, change)
	}
	registration := committed.Value.Registration.Seq
	before := len(wire())
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	await("the manifest sent again after the lost commit", func(sent []wireMessage) bool { return len(sent) > before })
	if manifest, err := native.DecodeContextManifest(wire()[before].body); err != nil || manifest.Change != change {
		t.Fatalf("the retry after the lost commit answer is %+v (%v), want the manifest again", manifest, err)
	}
	view := r.awaitView(s, "the registration in force and its read to the tail", func(v nativeclient.ContextView) bool {
		wire()
		return v.Registered && !v.Reading && v.ReadSeq == tail
	})
	if view.RegistrationSeq != registration {
		t.Fatalf("the session holds registration_seq %d, want %d, the registration the lost commit made", view.RegistrationSeq, registration)
	}

	texts, parts := map[string]bool{}, map[uint64][]byte{}
	for _, msg := range wire() {
		part, err := native.DecodeContextPartRequest(msg.body)
		if err != nil {
			if len(texts) != len(topics) || len(parts) != len(authority) {
				t.Fatalf("a manifest went with %d topic texts and %d authority parts staged, want %d and %d", len(texts), len(parts), len(topics), len(authority))
			}
			continue
		}
		for _, item := range part.Items {
			if item.Kind == native.ContextPartStagedAuthorityPart {
				parts[item.Index] = item.Bytes
				continue
			}
			text, err := listenerwire.DecodeCatchupTopicText(item.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			texts[text] = true
		}
	}
	for i, want := range authority {
		if !bytes.Equal(parts[uint64(i)], want) {
			t.Fatalf("authority part %d went as %d bytes, want the %d of the context's authority", i, len(parts[uint64(i)]), len(want))
		}
	}
	for _, topic := range topics {
		if !texts[topic] {
			t.Fatalf("the registration staged no text of topic %.32q", topic)
		}
	}
	if commits := r.registrationCommits(); commits != 1 {
		t.Fatalf("the head subject holds %d registration commits, want one", commits)
	}

	unmatched := 0
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountReplyUnmatched {
			unmatched++
		}
	}
	lostPart.Release()
	lostCommit.Release()
	r.countOf(nativeclient.CountReplyUnmatched, unmatched+2)
	if got, err := s.View(testwait.Context(t)); err != nil || got.ReadSeq != tail || got.RegistrationSeq != registration {
		t.Fatalf("after the late answers the session holds %+v (%v)", got, err)
	}

	for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbUnfollow, listenerwire.CatchupVerbFollow} {
		err := r.topicDone("the one-topic "+string(verb), topicCall(func() error {
			if verb == listenerwire.CatchupVerbFollow {
				return s.Follow(testwait.Context(t), r.ctx, topics[:1])
			}
			return s.Unfollow(testwait.Context(t), r.ctx, topics[:1])
		}))
		if err != nil {
			t.Fatalf("the one-topic %s: %v", verb, err)
		}
		sent := sentOn(tap.carried.all(), serviceSubject(t, verb, r.ctx))
		if len(sent) != 1 {
			t.Fatalf("the one-topic %s went as %d requests, want one", verb, len(sent))
		}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupFollowRequest](sent[0].body); verb == listenerwire.CatchupVerbFollow && err != nil {
			t.Fatalf("the one-topic follow is no canonical request: %v", err)
		}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](sent[0].body); verb == listenerwire.CatchupVerbUnfollow && err != nil {
			t.Fatalf("the one-topic unfollow is no canonical request: %v", err)
		}
	}
	if follows := r.writer.Head(liveSession, r.ctx).Value.Follows; !slices.Equal(follows, committed.Value.Follows) {
		t.Fatalf("after the one-topic unfollow and follow the service holds %d follows, want the registration's %d", len(follows), len(committed.Value.Follows))
	}

	for _, row := range []struct{ topic, word string }{
		{extraTopic, native.ContextRefusalTooManyTopics},
		{"notifications.ci.native-change", string(listenerwire.CatchupRefusalRestrictedLane)},
		{contracts.AgentSubject("INFRA", peerSession), "private_subject"},
	} {
		err := r.topicDone("the follow refused "+row.word, topicCall(func() error {
			return s.Follow(testwait.Context(t), r.ctx, []string{row.topic})
		}))
		var refused *nativeclient.TopicsRefused
		if !errors.As(err, &refused) || string(refused.Refusal.Code) != row.word {
			t.Fatalf("the follow of %s returned %v, want the service's %s", row.topic, err, row.word)
		}
	}
}

// libs-v-merged-view-go, the bare answers of a change on real NATS, with a stand-in for the
// service: an unfollow goes as one canonical request; a commit and then a refusal that name another
// change, each on the attempt's own inbox, are dropped and counted, and the unfollow goes again
// under its change id; the NATS Services error 400 of bad_request, private_subject and
// restricted_lane each end it, and the follows the session holds stay. Catches: a session that
// takes another change's answer, or retries a 400.
func TestLibsVMergedViewChangesBareAnswersAndServiceErrorsOnNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	identity, tail := r.writer.MailboxIdentity(), r.writer.MailboxTail()
	tailSubject, readSubject := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx), serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	answerer := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	requests := make(chan *nats.Msg, 8)
	if _, err := answerer.Subscribe(native.CatchupPrefix+"*.session."+liveSession+".*", func(msg *nats.Msg) {
		switch msg.Subject {
		case tailSubject:
			if req, ok := decoded[listenerwire.CatchupTailRequest](t, msg); ok {
				respond(t, msg, listenerwire.CatchupTailAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupTailResult{MailboxStreamID: identity, TailSeq: tail, TailAt: time.Now(), Registration: tailRegistrationOf(pairOfRig(r), identity, time.Now())}})
			}
		case readSubject:
			if req, ok := decoded[listenerwire.CatchupCatchupRequest](t, msg); ok {
				cursor := req.MailboxSeq
				if cursor == nil {
					cursor = req.ReadSeq
				}
				respond(t, msg, listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupFramesResult{MailboxStreamID: identity, TailSeq: max(tail, *cursor), TailAt: time.Now(), LastFrameSeq: *cursor}})
			}
		default:
			requests <- msg
		}
	}); err != nil {
		t.Fatalf("subscribe the stand-in: %v", err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, tailSubject)
	s := r.connected(testnats.StartProxy(t, r.cluster.Servers[0].URL()), newWireTap())
	refusedAfter := func(what string, answer func() error) {
		t.Helper()
		count := len(r.counts.all())
		if err := answer(); err != nil {
			t.Fatal(err)
		}
		r.until(what, func() bool {
			return slices.ContainsFunc(r.counts.all()[count:], func(c nativeclient.Count) bool { return c.Reason == nativeclient.CountReplyRefused })
		})
	}
	attempt := func(what, change string) *nats.Msg {
		t.Helper()
		msg := testwait.Receive(t, what, requests)
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](msg.Data)
		if err != nil || len(msg.Data) > native.ContextPartRequestMaxBytes {
			t.Fatalf("%s went as %d bytes that are no canonical unfollow: %v", what, len(msg.Data), err)
		}
		if change != "" && req.Change != change {
			t.Fatalf("%s went under change %s, want %s", what, req.Change, change)
		}
		return msg
	}
	for _, word := range []string{string(listenerwire.CatchupRefusalBadRequest), "private_subject", string(listenerwire.CatchupRefusalRestrictedLane)} {
		done := topicCall(func() error { return s.Unfollow(testwait.Context(t), r.ctx, []string{liveSendSubject}) })
		first := attempt("the unfollow", "")
		req, _ := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](first.Data)
		refusedAfter("a commit of another change dropped", func() error {
			body, err := native.EncodeContextCommitAnswer(*commitOfChange(id.New(), registrationSeq+1))
			if err == nil {
				err = first.Respond(body)
			}
			return err
		})
		pendingTopic(t, "the unfollow answered for another change", done)
		r.clock.Advance(sessionPeriods.CatchupAnswer)
		second := attempt("the unfollow's retry", req.Change)
		refusedAfter("a refusal of another change dropped", func() error {
			body, err := native.EncodeContextRefusal(native.ContextRefusal{Change: id.New(), Refused: native.ContextRefusalAuthorityMismatch})
			if err == nil {
				err = second.Respond(body)
			}
			return err
		})
		pendingTopic(t, "the unfollow refused for another change", done)
		r.clock.Advance(sessionPeriods.CatchupAnswer)
		third := attempt("the unfollow's second retry", req.Change)
		if err := answerer.PublishMsg(&nats.Msg{Subject: third.Reply, Header: nats.Header{"Nats-Service-Error-Code": {"400"}, "Nats-Service-Error": {word}}}); err != nil {
			t.Fatal(err)
		}
		var refused *nativeclient.TopicsRefused
		if err := r.topicDone("the unfollow answered "+word, done); !errors.As(err, &refused) || string(refused.Refusal.Code) != word {
			t.Fatalf("the unfollow answered 400 %s returned %v", word, err)
		}
		if v, err := s.View(testwait.Context(t)); err != nil || !slices.Equal(v.Topics, []string{liveSendSubject}) {
			t.Fatalf("after the 400 %s the session follows %q (%v)", word, v.Topics, err)
		}
		select {
		case extra := <-requests:
			t.Fatalf("the session sent %s after a 400 ended its change", extra.Subject)
		default:
		}
	}
}
