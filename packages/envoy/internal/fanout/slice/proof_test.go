package slice

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestWhatAMailboxProvesOfACopy(t *testing.T) {
	const ms, us = int64(1e6), int64(1e3)
	entry := func(seq uint64, header native.CopyHeader, gap native.FanoutGap, at int64) copywrite.Result {
		return copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: seq}, At: at * ms, Header: header, Gap: gap}
	}
	of := func(seq, logSeq uint64, at int64, change uint64, id string) copywrite.Result {
		return entry(seq, native.CopyHeader{LogSeq: logSeq, LogTime: at*ms + us, Change: change, MessageID: id, Kind: native.SessionMailCopyKindMessage}, native.FanoutGap{}, at+1)
	}
	gap := func(seq uint64, gap native.FanoutGap, at int64, change uint64, id string) copywrite.Result {
		return entry(seq, native.CopyHeader{Change: change, MessageID: id, Kind: native.SessionLiveGap}, gap, at)
	}
	stands := func(above uint64, entries ...copywrite.Result) *proof {
		p := newProof(above)
		for _, r := range entries {
			p.take(r, everyEntry)
		}
		return p
	}
	earlier := func(p *proof, r copywrite.Result, bound uint64) *proof {
		p.take(r, bound)
		return p
	}
	servedUnder := func(p *proof, r copywrite.Result, bound uint64) *proof {
		p.take(r, bound)
		p.takeServed(r, bound)
		return p
	}
	served := func(p *proof, r copywrite.Result) *proof { return servedUnder(p, r, everyEntry) }
	message := route.Copy{Kind: native.SessionMailCopyKindMessage, MessageID: "own", Change: 2}
	word := route.Copy{Kind: native.SessionMailCopyKindProjectRemoved, MessageID: "word", Change: 2}
	tooLarge := message
	tooLarge.Kind = native.SessionMailCopyKindTooLarge
	earlierStay := message
	earlierStay.Change = 1
	stood := native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: 30}
	missing := native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: 20, LogTime: 200 * ms}
	for _, c := range []struct {
		name    string
		proof   *proof
		copy    route.Copy
		missing bool
		want    finding
	}{
		{"an-empty-mailbox", stands(0), message, false, absent},
		{"the-copy-itself", stands(0, of(5, 20, 200, 2, "own")), message, false, given},
		{"another-copy-of-the-message", stands(0, of(5, 20, 200, 2, "first")), message, false, given},
		{"a-copy-of-the-message-in-an-earlier-stay", stands(0, of(5, 20, 200, 1, "first")), message, false, absent},
		{"the-same-text-at-an-earlier-number", stands(0, of(5, 19, 190, 2, "own")), message, false, absent},
		{"a-message-too-large-to-copy", stands(0, of(5, 20, 200, 2, "first")), tooLarge, false, given},
		{"a-later-message-over-one-too-large", stands(0, of(5, 21, 210, 2, "above")), tooLarge, false, hidden},
		{"an-earlier-message", stands(0, of(5, 19, 190, 2, "below")), message, false, absent},
		{"a-later-message-of-the-stay", stands(0, of(5, 21, 210, 2, "above")), message, false, hidden},
		{"a-later-message-of-an-earlier-stay", stands(0, of(5, 21, 210, 1, "above")), message, false, absent},
		{"a-later-stay", stands(0, of(5, 21, 210, 3, "above")), message, false, given},
		{"another-message-at-the-number", stands(0, of(5, 20, 199, 2, "lost")), message, false, contradicted},
		{"a-numbered-gap-stored-after-the-message", stands(0, gap(6, stood, 201, 1, "gap")), message, false, given},
		{"a-numbered-gap-stored-before-the-message", stands(0, gap(6, stood, 199, 2, "gap")), message, false, absent},
		{"such-a-gap-under-a-later-message", stands(0, gap(6, stood, 199, 2, "gap"), of(7, 21, 210, 2, "above")), message, false, hidden},
		{"a-gap-below-the-message", stands(0, gap(6, native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: 19}, 300, 2, "gap")), message, false, absent},
		{"a-gap-without-a-number", stands(0, gap(6, native.FanoutGap{Reason: native.FanoutGapRowLost}, 300, 2, "gap")), message, false, absent},
		{"a-gap-in-the-message's-place", stands(0, gap(6, missing, 300, 2, "gap"), of(7, 21, 210, 2, "above")), message, false, given},
		{"that-gap-itself", stands(0, of(7, 21, 210, 2, "above")), message, true, absent},
		{"that-gap-written-before", stands(0, gap(6, missing, 300, 1, "gap"), of(7, 21, 210, 2, "above")), message, true, given},
		{"below-what-was-read", stands(20, of(7, 21, 210, 2, "above")), message, false, unproved},
		{"below-what-was-read-and-served", served(stands(20), of(7, 20, 200, 2, "first")), message, false, given},
		{"under-the-copy-that-ends-the-reading", served(stands(0), of(7, 21, 210, 2, "above")), message, false, given},
		{"an-earlier-stay-under-that-copy", served(stands(0), of(7, 21, 210, 2, "above")), earlierStay, false, given},
		{"a-copy-under-an-earlier-log-stored-later", earlier(stands(0), of(7, 90, 200, 2, "old"), 10), message, false, given},
		{"a-copy-under-an-earlier-log-stored-before", earlier(stands(0), of(7, 90, 199, 2, "old"), 10), message, false, absent},
		{"a-copy-under-an-earlier-log-stored-before-in-the-same-millisecond", earlier(stands(0), entry(7, native.CopyHeader{LogSeq: 90, LogTime: 200 * ms, Change: 2, MessageID: "old", Kind: native.SessionMailCopyKindMessage}, native.FanoutGap{}, 201), 10), message, false, absent},
		{"the-message-under-an-earlier-log", earlier(stands(0), of(7, 20, 200, 2, "old"), 50), message, false, given},
		{"another-time-under-an-earlier-log", earlier(stands(0), of(7, 20, 199, 2, "old"), 50), message, false, absent},
		{"the-next-message-of-the-millisecond-of-one-served-under-an-earlier-log", servedUnder(stands(0), of(7, 19, 200, 2, "old"), 50), message, false, absent},
		{"a-word-below-a-message", stands(0, of(7, 21, 210, 2, "above")), word, false, absent},
		{"the-word-itself", stands(0, of(7, 21, 210, 2, "above"), entry(8, native.CopyHeader{LogSeq: 20, LogTime: 200 * ms, Change: 2, MessageID: "word", Kind: native.SessionMailCopyKindProjectRemoved}, native.FanoutGap{}, 220)), word, false, given},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.proof.of(c.copy, route.Message{Seq: 20, StoredAt: 200*ms + us}, c.missing); got != c.want {
				t.Fatalf("%s: a copy of message 20 is found %d, want %d", c.name, got, c.want)
			}
		})
	}
}
