package nativeclient_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// A registration, a follow and an unfollow that each fit one request, refused text_missing and
// then authority_missing, send that same request again each time on a reply inbox of its own,
// carrying every text and the authority again under the same change id, and the commit then ends
// the change. Catches: a session that takes either refusal as final, or retries only a change in
// parts.
func TestSessionSmallChangesResendTheirDataAfterMissingRefusals(t *testing.T) {
	t.Parallel()
	for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow} {
		t.Run(string(verb), func(t *testing.T) {
			t.Parallel()
			var r *sessionRig
			var done <-chan error
			if verb == listenerwire.CatchupVerbRegister {
				r = startSessionRig(t, nil, nil)
				r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 3)
			} else {
				r = startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
				r.connect(3)
				r.readDone()
				done = topicCall(func() error {
					if verb == listenerwire.CatchupVerbFollow {
						return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic})
					}
					return r.s.Unfollow(testwait.Context(t), r.ctx, []string{originTopic})
				})
			}
			first := r.requestOf(verb, 1)
			var change string
			if verb == listenerwire.CatchupVerbRegister {
				change = r.registerRequest(first).Change
			} else {
				change = r.topicRequest(first, verb).Change
			}
			p := first
			for n, word := range []string{native.ContextRefusalTextMissing, native.ContextRefusalAuthorityMissing} {
				answerOn(r, p, native.ContextRefusal{Change: change, Refused: word}, native.EncodeContextRefusal)
				p = r.requestOf(verb, n+2)
				if !bytes.Equal(first.msg.Data, p.msg.Data) || first.msg.Reply == p.msg.Reply {
					t.Fatalf("small %s did not restore its complete data under the same change on a new reply token", verb)
				}
			}
			if verb == listenerwire.CatchupVerbRegister {
				answerOn(r, p, listenerwire.CatchupRegisterResult{Commit: *commitOfChange(change, registrationSeq), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
				if got := r.positionStored(1); got.RegistrationSeq != registrationSeq {
					t.Fatalf("restored registration wrote %+v", got)
				}
			} else {
				answerOn(r, p, *commitOfChange(change, registrationSeq+1), native.EncodeContextCommitAnswer)
				committedTopic(t, "the restored small change", done)
			}
		})
	}
}

// A follow's bare answer is taken only on its own reply inbox and only when it names the follow's
// change: each of the nine refusal words and a commit that name another change, and an answer on
// an inbox no request holds, are dropped and counted, and the follow's own commit then ends it; a
// retirement's commit is held to its change in the same way. Catches: a session that correlates a
// bare answer by its inbox alone.
func TestSessionBareChangeAnswersRequireTheirInboxAndChange(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
	r.connect(3)
	r.readDone()
	done := topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}) })
	p := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	req := r.topicRequest(p, listenerwire.CatchupVerbFollow)
	wrong := id.New()
	for n, word := range []string{
		native.ContextRefusalTooManyTopics, native.ContextRefusalTooManyContexts,
		native.ContextRefusalTransferPending, native.ContextRefusalUnavailable,
		native.ContextRefusalTextMissing, native.ContextRefusalAuthorityMissing,
		native.ContextRefusalAuthorityMismatch, native.ContextRefusalRetired, native.ContextRefusalUnknown,
	} {
		answerOn(r, p, native.ContextRefusal{Change: wrong, Refused: word}, native.EncodeContextRefusal)
		r.countOf(nativeclient.CountReplyRefused, n+1)
		pendingTopic(t, word+" for another change", done)
	}
	answerOn(r, p, *commitOfChange(wrong, registrationSeq+1), native.EncodeContextCommitAnswer)
	r.countOf(nativeclient.CountReplyRefused, 10)
	body, err := native.EncodeContextCommitAnswer(*commitOfChange(req.Change, registrationSeq+1))
	if err != nil {
		t.Fatal(err)
	}
	r.inject(&nats.Msg{Subject: r.replyPrefix + "." + id.New(), Data: body})
	r.countOf(nativeclient.CountReplyUnmatched, 1)
	pendingTopic(t, "an answer on another inbox", done)
	answerOn(r, p, *commitOfChange(req.Change, registrationSeq+1), native.EncodeContextCommitAnswer)
	committedTopic(t, "the correlated bare commit", done)

	ended := endOf(t, r.s)
	retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	rq, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](retire.msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	answerOn(r, retire, *commitOfChange(wrong, registrationSeq+2), native.EncodeContextCommitAnswer)
	r.countOf(nativeclient.CountReplyRefused, 11)
	answerOn(r, retire, *commitOfChange(rq.Change, registrationSeq+2), native.EncodeContextCommitAnswer)
	if got := endedWell(t, testwait.Receive(t, "the bare retirement", ended)); len(got.Retirements) != 1 || got.Retirements[0].Result == nil || got.Retirements[0].Result.Change != rq.Change {
		t.Fatalf("retirement report %+v", got)
	}
}

// A registration's bare result that names another change, and the old result wrapped under a
// request id, are dropped and counted; the bare result of its own change puts it in force. Catches:
// a session that takes another change's registration, or still reads the old wrapper.
func TestSessionBareRegistrationRejectsAnotherChangeAndAnOldWrapper(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 3)
	p := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	req := r.registerRequest(p)
	result := listenerwire.CatchupRegisterResult{Commit: *commitOfChange(id.New(), registrationSeq), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}
	answerOn(r, p, result, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	r.countOf(nativeclient.CountReplyRefused, 1)
	result.Commit.Change = req.Change
	body, err := listenerwire.EncodeCatchup(result)
	if err != nil {
		t.Fatal(err)
	}
	r.inject(&nats.Msg{Subject: p.msg.Reply, Data: append(append([]byte(`{"request_id":"`+req.RequestID+`","result":`), body...), '}')})
	r.countOf(nativeclient.CountReplyRefused, 2)
	answerOn(r, p, result, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	if got := r.positionStored(1); got.RegistrationSeq != registrationSeq {
		t.Fatalf("bare registration wrote %+v", got)
	}
}

// A NATS Services error 400 whose word is bad_request, private_subject or restricted_lane ends a
// registration, a follow, an unfollow and a retirement with no retry: TopicsRefused for a topic
// change, which leaves the held follows, and ServiceRefused otherwise, each counted once under its
// word. Catches: a session that retries a 400, or counts it under any other detail.
func TestSessionContextService400WordsAreTerminal(t *testing.T) {
	t.Parallel()
	for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow, listenerwire.CatchupVerbRetire} {
		for _, word := range []string{"bad_request", "private_subject", "restricted_lane"} {
			t.Run(string(verb)+"/"+word, func(t *testing.T) {
				t.Parallel()
				var r *sessionRig
				var done <-chan error
				var ended <-chan endResult
				if verb == listenerwire.CatchupVerbRegister {
					r = startSessionRig(t, nil, nil)
					r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 3)
				} else {
					r = startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
					r.connect(3)
					r.readDone()
					switch verb {
					case listenerwire.CatchupVerbFollow:
						done = topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}) })
					case listenerwire.CatchupVerbUnfollow:
						done = topicCall(func() error { return r.s.Unfollow(testwait.Context(t), r.ctx, []string{originTopic}) })
					default:
						ended = endOf(t, r.s)
					}
				}
				p := r.requestOf(verb, 1)
				p.link.in <- &nats.Msg{Subject: p.msg.Reply, Header: nats.Header{"Nats-Service-Error-Code": {"400"}, "Nats-Service-Error": {word}}}
				var got error
				switch verb {
				case listenerwire.CatchupVerbRegister:
					r.countOf(nativeclient.CountRefusal, 1)
					got = r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic})
				case listenerwire.CatchupVerbRetire:
					report := endedWell(t, testwait.Receive(t, "the terminal retirement", ended))
					if len(report.Retirements) != 1 || report.Retirements[0].Result != nil || report.Retirements[0].Refusal != nil {
						t.Fatalf("terminal retirement report %+v", report)
					}
					got = report.Retirements[0].Err
				default:
					got = testwait.Receive(t, "the terminal topic change", done)
					var refused *nativeclient.TopicsRefused
					if !errors.As(got, &refused) || string(refused.Refusal.Code) != word {
						t.Fatalf("400 %s returned %v", word, got)
					}
					view, err := r.s.View(testwait.Context(t))
					if err != nil || !slices.Equal(view.Topics, []string{originTopic}) {
						t.Fatalf("refused topic change altered view %+v: %v", view, err)
					}
				}
				if verb == listenerwire.CatchupVerbRegister || verb == listenerwire.CatchupVerbRetire {
					var refused *nativeclient.ServiceRefused
					if !errors.As(got, &refused) || refused.Code != word {
						t.Fatalf("400 %s returned %v", word, got)
					}
				}
				if c := r.countOf(nativeclient.CountRefusal, 1); c.Detail != word {
					t.Fatalf("400 %s was counted %+v, want its word", word, c)
				}
			})
		}
	}
}
