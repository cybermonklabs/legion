//go:build natslive

package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type amendedMarkerHost struct {
	*standIn
	events       *recorded[string]
	copies       *recorded[nativeclient.Copy]
	gaps         *recorded[nativeclient.Gap]
	sources      *recorded[savedSourceCall]
	lossDetected *recorded[nativeclient.SourcePlace]

	savedEntered chan struct{}
	savedRelease chan struct{}
	savedOnce    sync.Once

	mu             sync.Mutex
	handledSources map[nativeclient.SourcePlace]bool
	waitOnce       map[string]bool
	reportEntered  map[string]chan struct{}
	reportRelease  map[string]chan struct{}
	handleHook     func(context.Context, nativeclient.Copy) (nativeclient.HostOutcome, error, bool)
}

func newAmendedMarkerHost(base *standIn) *amendedMarkerHost {
	return &amendedMarkerHost{
		standIn:        base,
		events:         &recorded[string]{},
		copies:         &recorded[nativeclient.Copy]{},
		gaps:           &recorded[nativeclient.Gap]{},
		sources:        &recorded[savedSourceCall]{},
		lossDetected:   &recorded[nativeclient.SourcePlace]{},
		handledSources: map[nativeclient.SourcePlace]bool{},
		waitOnce:       map[string]bool{},
		reportEntered:  map[string]chan struct{}{},
		reportRelease:  map[string]chan struct{}{},
	}
}

func (h *amendedMarkerHost) gateSavedSource() (entered <-chan struct{}, release chan struct{}) {
	e, r := make(chan struct{}), make(chan struct{})
	h.savedEntered, h.savedRelease = e, r
	return e, r
}

func (h *amendedMarkerHost) gateReport(key string) (entered <-chan struct{}, release chan struct{}) {
	e, r := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.reportEntered[key] = e
	h.reportRelease[key] = r
	h.mu.Unlock()
	return e, r
}

func (h *amendedMarkerHost) forgetSourcesAbove(seq uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for src := range h.handledSources {
		if src.Seq > seq {
			delete(h.handledSources, src)
		}
	}
}

func (h *amendedMarkerHost) SavedSourcePlace(ctx context.Context, sid, cid string, source *nativeclient.SourcePlace) {
	h.sources.add(savedSourceCall{session: sid, context: cid, source: source})
	h.events.add("saved-enter:" + cid)
	if h.savedEntered != nil {
		h.savedOnce.Do(func() { close(h.savedEntered) })
	}
	if h.savedRelease != nil {
		select {
		case <-h.savedRelease:
		case <-ctx.Done():
			return
		}
	}
	if source != nil {
		h.mu.Lock()
		known := h.handledSources[*source]
		h.mu.Unlock()
		if !known {
			h.lossDetected.add(*source)
		}
	}
	h.events.add("saved-return:" + cid)
}

func (h *amendedMarkerHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	h.events.add(fmt.Sprintf("handle:%s:%d", c.MailboxSubject, c.MailboxSeq))
	h.copies.add(c)
	h.mu.Lock()
	hook := h.handleHook
	h.mu.Unlock()
	if hook != nil {
		if outcome, err, done := hook(ctx, c); done {
			return outcome, err
		}
	}
	outcome, err := h.standIn.Handle(ctx, c)
	if err == nil && (outcome == nativeclient.HostApplied || outcome == nativeclient.HostAlreadyApplied) && c.Source != nil {
		h.mu.Lock()
		h.handledSources[*c.Source] = true
		h.mu.Unlock()
	}
	return outcome, err
}

func (h *amendedMarkerHost) ReportGap(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
	h.events.add(fmt.Sprintf("gap:%s:%s:%d", g.Kind, g.MailboxSubject, g.MailboxSeq))
	h.gaps.add(g)
	h.mu.Lock()
	gateKey := g.RecordKey
	if h.reportRelease[gateKey] == nil {
		gateKey = g.Kind
	}
	entered := h.reportEntered[gateKey]
	release := h.reportRelease[gateKey]
	if entered != nil {
		delete(h.reportEntered, gateKey)
	}
	wait := h.waitOnce[g.Kind] || h.waitOnce["all"]
	if h.waitOnce[g.Kind] {
		delete(h.waitOnce, g.Kind)
	}
	h.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return nativeclient.HostWait, ctx.Err()
		}
	}
	if wait {
		return nativeclient.HostWait, nil
	}
	return h.standIn.ReportGap(ctx, g)
}

func seedStoredMarker(t *testing.T, r *liveRig, cid, kind, gapContext, gapLoss string, firstSeq uint64) uint64 {
	t.Helper()
	mailbox := mailboxOfLive(t, cid)
	identity := r.writer.MailboxIdentity()
	m := native.FanoutMarker{
		Kind:            kind,
		MailboxSubject:  mailbox,
		MailboxStreamID: identity,
		Nonce:           id.New(),
	}
	if kind == native.GapKindContextUnknown {
		m.GapContext = gapContext
		m.GapLoss = gapLoss
	} else {
		m.GapStreamID = identity
		m.GapFirstSeq = firstSeq
	}
	return storeFanoutMarker(t, r, m, "")
}

func amendedOffline(r *liveRig, s *nativeclient.Session) {
	r.t.Helper()
	for _, conn := range r.conns.all() {
		conn.Close()
	}
	r.viewOf(s, r.ctx, "the old context's lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
}

func setNotificationsMaxMsgSize(t *testing.T, r *liveRig, limit int32) {
	t.Helper()
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	cfg := info.Config
	cfg.MaxMsgSize = limit
	if _, err := r.operator.UpdateStream(testwait.Context(t), cfg); err != nil {
		t.Fatalf("update %s max_msg_size to %d: %v", bus.Stream, limit, err)
	}
}

func amendedViewGoesOn(t *testing.T, tap *wireTap, ctx string) {
	t.Helper()
	written := positionsWritten(t, tap.carried.all(), ctx)
	for i := 1; i < len(written); i++ {
		if written[i].ReadSeq < written[i-1].ReadSeq {
			t.Fatalf("the context wrote %q: its view started again", writeLines(written))
		}
	}
}

func TestGoVAmendedMarkersCase1OtherMailboxMarkers(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	durable := r.durableHost()
	host := newAmendedMarkerHost(durable.run(nil))
	tap := newWireTap()

	c1 := mailOf("INFRA", 10)
	c1Seq := r.copyIn(r.ctx, c1, "")
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host
	})
	r.positionOf(r.ctx, "old context handled initial copy", func(p native.NativePosition) bool {
		return p.MailboxSeq == c1Seq
	})
	oldPos, _, ok := r.storedPosition(r.ctx)
	if !ok {
		t.Fatal("old context left no stored position")
	}

	amendedOffline(r, s)
	goneCtx := contextOf(t, "DOCS")
	lossHex := strings.Repeat("1a", 32)
	wantKey, err := native.GapLossRecordKey(lossHex)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{
		native.GapKindRetention,
		native.GapKindRepositoryWithheld,
		native.GapKindStreamReplaced,
		native.GapKindContextUnknown,
	}
	markerSeqs := make([]uint64, len(kinds))
	for i, kind := range kinds {
		markerSeqs[i] = seedStoredMarker(t, r, r.ctx, kind, goneCtx, lossHex, uint64(100+i))
	}
	c2 := mailOf("INFRA", 20)
	c2Seq := r.copyIn(r.ctx, c2, "")

	n := r.moveTo(s, "DOCS", "INFRA")
	nReg := r.registered(s, n)
	r.viewOf(s, n, "new context handled follow-up copy after all 4 markers", func(v nativeclient.ContextView) bool {
		amendedViewGoesOn(t, tap, n)
		return v.Registered && v.ReadSeq >= c2Seq && !v.Reading
	})
	r.positionOf(n, "new context wrote copy 2", func(p native.NativePosition) bool {
		amendedViewGoesOn(t, tap, n)
		return p.ReadSeq >= c2Seq && p.Outcome == native.OutcomeHandled
	})

	identity := r.writer.MailboxIdentity()
	gotGaps := host.gaps.all()
	var markerGaps []nativeclient.Gap
	for _, g := range gotGaps {
		if g.Kind == native.GapKindRetention && g.MailboxSeq == 0 {
			continue
		}
		markerGaps = append(markerGaps, g)
	}
	if len(markerGaps) != len(kinds) {
		t.Fatalf("reported %d stored markers (%+v), want %d", len(markerGaps), markerGaps, len(kinds))
	}
	for i, kind := range kinds {
		g := markerGaps[i]
		if kind == native.GapKindContextUnknown {
			if g.Kind != nativeclient.GapContextUnknown || g.Context != goneCtx || g.RecordKey != wantKey || g.MailboxSubject != "" || g.MailboxStreamID != "" || g.MailboxSeq != 0 {
				t.Fatalf("context_unknown gap %+v, want context %s key %s with no mailbox place", g, goneCtx, wantKey)
			}
			continue
		}
		if g.Kind != kind || g.MailboxSubject != r.mailbox || g.MailboxStreamID != identity || g.MailboxSeq != markerSeqs[i] {
			t.Fatalf("marker %d gap %+v, want kind %s mailbox %s stream %s seq %d", i, g, kind, r.mailbox, identity, markerSeqs[i])
		}
	}

	written := positionsWritten(t, tap.carried.all(), n)
	for _, seq := range markerSeqs {
		if !slices.ContainsFunc(written, func(p native.NativePosition) bool {
			return p.ReadSeq == seq && p.Outcome == native.OutcomeGap && p.MailboxSeq == 0 && p.SourceSeq == 0 && p.SourceStreamID == "" && p.MailboxStreamID == identity && p.RegistrationSeq == nReg
		}) {
			t.Fatalf("new context writes %+v lack OutcomeGap advance for marker seq %d keeping mailbox_seq 0, empty source, identity %s and registration %d", written, seq, identity, nReg)
		}
	}
	regs, acknowledged := len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbRegister, n))), len(acknowledgingRegistrations(t, tap, n))
	if regs != 2 || acknowledged != 1 {
		t.Fatalf("new context sent %d registrations, %d of them acknowledging a challenge, want its first and the one that acknowledges its missing head", regs, acknowledged)
	}
	afterOld, _, ok := r.storedPosition(r.ctx)
	if !ok || afterOld != oldPos {
		t.Fatalf("old context position moved from %+v to %+v", oldPos, afterOld)
	}
	ev := host.events.all()
	copyIdx := slices.Index(ev, fmt.Sprintf("handle:%s:%d", r.mailbox, c2Seq))
	if copyIdx < 0 {
		t.Fatalf("follow-up copy %d never reached Handle in %q", c2Seq, ev)
	}
	for i, kind := range kinds {
		wantEv := fmt.Sprintf("gap:%s:%s:%d", kind, r.mailbox, markerSeqs[i])
		if kind == native.GapKindContextUnknown {
			wantEv = fmt.Sprintf("gap:%s::0", nativeclient.GapContextUnknown)
		}
		gapIdx := slices.Index(ev, wantEv)
		if gapIdx < 0 || gapIdx > copyIdx {
			t.Fatalf("event %q at %d, want before copy %d at %d in %q", wantEv, gapIdx, c2Seq, copyIdx, ev)
		}
	}
	var gotC2 *nativeclient.Copy
	for _, cp := range host.copies.all() {
		if cp.MailboxSeq == c2Seq {
			v := cp
			gotC2 = &v
		}
	}
	if gotC2 == nil || gotC2.Source == nil || *gotC2.Source != (nativeclient.SourcePlace{StreamID: c2.source, Seq: c2.sourceSeq}) {
		t.Fatalf("follow-up copy %+v, want source %s/%d", gotC2, c2.source, c2.sourceSeq)
	}
}

func TestGoVAmendedMarkersCase2FullMarkerPage(t *testing.T) {
	t.Parallel()
	const sourceLimit = 4096
	r := newLiveRig(t, false)
	setNotificationsMaxMsgSize(t, r, sourceLimit)
	catchuptest.Start(t, r.cluster)
	r.position()
	durable := r.durableHost()
	host := newAmendedMarkerHost(durable.run(nil))
	tap := newWireTap()

	c1 := mailOf("INFRA", 10)
	c1Seq := r.copyIn(r.ctx, c1, "")
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host
	})
	r.positionOf(r.ctx, "old context handled c1", func(p native.NativePosition) bool { return p.MailboxSeq == c1Seq })
	oldPos, _, ok := r.storedPosition(r.ctx)
	if !ok {
		t.Fatal("old context left no stored position")
	}

	amendedOffline(r, s)
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	goneCtx := contextOf(t, "DOCS")
	sampleHeader, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind:            native.GapKindRepositoryWithheld,
		MailboxSubject:  r.mailbox,
		MailboxStreamID: r.writer.MailboxIdentity(),
		GapStreamID:     r.writer.MailboxIdentity(),
		GapFirstSeq:     1,
		Nonce:           id.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sampleFrame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: r.mailbox, Sequence: 99, StoredAt: time.Now().UTC(), Headers: sampleHeader.Map()},
		ReadStreamID: r.writer.MailboxIdentity(),
		RequestID:    id.New(),
		LastSequence: 98,
	})
	if err != nil {
		t.Fatal(err)
	}
	encodedSample, err := native.EncodeHeaderBlock(sampleFrame)
	if err != nil {
		t.Fatal(err)
	}
	markerCount := max(int(budget/int64(len(encodedSample)))+6, 12)
	kinds := []string{
		native.GapKindRetention,
		native.GapKindRepositoryWithheld,
		native.GapKindStreamReplaced,
		native.GapKindContextUnknown,
	}
	markerSeqs := make([]uint64, markerCount)
	for i := range markerCount {
		lossHex := fmt.Sprintf("%064x", i+1)
		markerSeqs[i] = seedStoredMarker(t, r, r.ctx, kinds[i%len(kinds)], goneCtx, lossHex, uint64(200+i))
	}
	c2 := mailOf("INFRA", 25)
	c2Seq := r.copyIn(r.ctx, c2, "")

	n := r.moveTo(s, "DOCS", "INFRA")
	r.viewOf(s, n, "new context passed full marker page and handled c2", func(v nativeclient.ContextView) bool {
		return v.Registered && v.ReadSeq >= c2Seq && !v.Reading
	})
	r.positionOf(n, "new context wrote c2", func(p native.NativePosition) bool {
		return p.ReadSeq >= c2Seq && p.Outcome == native.OutcomeHandled
	})

	readSubj := serviceSubject(t, listenerwire.CatchupVerbCatchup, n)
	paged, firstReq, firstAns := r.readResult(tap, readSubj, prefixOf(t, n), 0)
	if !firstAns.BoundEnded || firstAns.LastFrameSeq == 0 || firstAns.LastFrameSeq >= c2Seq {
		t.Fatalf("first page req %+v ans %+v, want BoundEnded marker-only page ending before copy %d", firstReq, firstAns, c2Seq)
	}
	after := tap.requestsSent(t, readSubj)[paged+1:]
	if len(after) == 0 || after[0].ReadSeq == nil || *after[0].ReadSeq != firstAns.LastFrameSeq {
		t.Fatalf("next page requests %+v, want continuation from read_seq %d", after, firstAns.LastFrameSeq)
	}
	var reported []nativeclient.Gap
	for _, g := range host.gaps.all() {
		if g.Kind == native.GapKindRetention && g.MailboxSeq == 0 {
			continue
		}
		reported = append(reported, g)
	}
	if len(reported) != markerCount {
		t.Fatalf("reported %d stored markers, want %d", len(reported), markerCount)
	}
	for i, g := range reported {
		if wantKind := kinds[i%len(kinds)]; wantKind != native.GapKindContextUnknown && (g.Kind != wantKind || g.MailboxSeq != markerSeqs[i]) {
			t.Fatalf("marker %d reported %+v, want kind %s seq %d", i, g, wantKind, markerSeqs[i])
		}
	}
	afterOld, _, ok := r.storedPosition(r.ctx)
	if !ok || afterOld != oldPos {
		t.Fatalf("old context position moved from %+v to %+v", oldPos, afterOld)
	}
	durable.shownOnce(t, c1, c2)
}

func TestGoVAmendedMarkersCase3FrameRetentionGap(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	r.storePosition(native.NativePosition{
		MailboxSeq:  r.marker,
		ReadSeq:     r.marker,
		AccountedAt: time.Now().Add(-100 * time.Hour).UTC(),
		Outcome:     native.OutcomeAccounted,
		Activated:   true,
	})
	deleted := r.copyIn(r.ctx, mailOf("INFRA", 1), "")
	mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailboxes.DeleteMsg(testwait.Context(t), deleted); err != nil {
		t.Fatal(err)
	}
	c2 := mailOf("INFRA", 2)
	c2Seq := r.copyIn(r.ctx, c2, "")

	durable := r.durableHost()
	host1 := newAmendedMarkerHost(durable.run(nil))
	killed := make(chan struct{})
	host1.handleHook = func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error, bool) {
		if c.MailboxSeq == c2Seq {
			close(killed)
			<-ctx.Done()
			return nativeclient.HostWait, ctx.Err(), true
		}
		return "", nil, false
	}
	s1 := r.startWith(r.cluster.URLs(), "nativeclient-run1-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = host1
	})
	r.awaitView(s1, "copy 2 at the host after the frame's retention gap", func(v nativeclient.ContextView) bool {
		if v.ReadSeq >= c2Seq || v.MailboxSeq >= c2Seq {
			t.Fatalf("the frame's retention gap moved the context to read_seq %d and mailbox_seq %d, past copy %d", v.ReadSeq, v.MailboxSeq, c2Seq)
		}
		select {
		case <-killed:
			return true
		default:
			return false
		}
	})
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(host1.gaps.all(), func(g nativeclient.Gap) bool {
		return g.Kind == native.GapKindRetention && g.FirstSeq == c2Seq
	}) {
		t.Fatalf("run 1 gaps %+v, want frame retention gap with first_seq %d", host1.gaps.all(), c2Seq)
	}
	pos, _, ok := r.storedPosition(r.ctx)
	if !ok || pos.ReadSeq >= c2Seq || pos.MailboxSeq >= c2Seq {
		t.Fatalf("frame retention gap moved position to %+v past copy %d", pos, c2Seq)
	}

	host2, tap := newAmendedMarkerHost(durable.run(nil)), newWireTap()
	s2 := r.startWith(r.cluster.URLs(), "nativeclient-run2-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host2
	})
	r.awaitView(s2, "restarted session handled copy 2", func(v nativeclient.ContextView) bool {
		return v.MailboxSeq >= c2Seq && !v.Reading
	})
	r.positionOf(r.ctx, "copy 2 durable after restart", func(p native.NativePosition) bool { return p.MailboxSeq == c2Seq })
	if written := positionsWritten(t, tap.carried.all(), r.ctx); !slices.ContainsFunc(written, func(p native.NativePosition) bool {
		return p.MailboxSeq == c2Seq && p.Outcome == native.OutcomeHandled
	}) {
		t.Fatalf("the restarted session wrote %q, want copy %d handled", writeLines(written), c2Seq)
	}
	durable.shownOnce(t, c2)
}

func TestGoVAmendedMarkersCase4ViewRestartQueuedMarkerAndFinishedPage(t *testing.T) {
	t.Parallel()
	const sourceLimit = 64 << 10
	r := newLiveRig(t, false)
	setNotificationsMaxMsgSize(t, r, sourceLimit)
	catchuptest.Start(t, r.cluster)
	r.position()

	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("p", int(budget)*6/10)
	largeOwn := func(n int) (publication, uint64) {
		p := mailOf("INFRA", n)
		env := r.envelope(n)
		p.body = append(env[:len(env)-1:len(env)-1], []byte(`,"payload":"`+payload+`"}`)...)
		return p, r.copyIn(r.ctx, p, "")
	}
	p1, _ := largeOwn(1)
	p2, seq2 := largeOwn(2)
	durable := r.durableHost()
	host := newAmendedMarkerHost(durable.run(nil))
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host
	})
	r.positionOf(r.ctx, "initial own page handled", func(p native.NativePosition) bool { return p.MailboxSeq == seq2 })
	r.awaitView(s, "initial read settled", func(v nativeclient.ContextView) bool { return v.Activated && !v.Reading && v.MailboxSeq == seq2 })
	beforeCopies := len(host.copies.all())
	readsFrom := func() map[uint64]int {
		reads := map[uint64]int{}
		for _, req := range tap.requestsSent(t, serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)) {
			if req.ReadSeq != nil {
				reads[*req.ReadSeq]++
			}
		}
		return reads
	}

	sibling := contextOf(t, "DOCS", "INFRA")
	older := accessIssueMail(t, 3)
	older.source, older.sourceSeq = r.writer.NotificationsIdentity(), 1
	olderSeq := r.copyIn(sibling, older, "")

	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       liveSession,
		ContextID:       r.ctx,
		Kind:            listenerwire.CatchupContextRetirement,
		Change:          id.New(),
		Scope:           liveToken.Scope,
		Projects:        liveToken.Projects,
		Topics:          []string{liveSendSubject},
		NamedSeq:        &r.registration,
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	newReg := r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       liveSession,
		ContextID:       r.ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          id.New(),
		Scope:           liveToken.Scope,
		Projects:        liveToken.Projects,
		Topics:          []string{liveSendSubject, accessIssueTopic},
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	pairMarkerSeq := storeRegistrationMarkerUnder(t, r, r.writer.NotificationsIdentity(), newReg)
	queuedMarkerSeq := seedStoredMarker(t, r, r.ctx, native.GapKindRepositoryWithheld, "", "", 500)
	afterCopy := mailOf("INFRA", 4)
	afterSeq := r.copyIn(r.ctx, afterCopy, "")

	r.awaitView(s, "restarted view delivered older copy, passed finished page and delivered mail behind it", func(v nativeclient.ContextView) bool {
		if v.RegistrationSeq == newReg && v.ReadSeq >= olderSeq && !slices.ContainsFunc(host.copies.all(), func(c nativeclient.Copy) bool { return c.MailboxSeq == olderSeq }) {
			t.Fatalf("the restarted view passed the older copy %d at read_seq %d with no Handle call", olderSeq, v.ReadSeq)
		}
		// The real service refuses a read now and then, and the session asks again from the same place.
		for seq, n := range readsFrom() {
			if n > 5 {
				t.Fatalf("the restarted view read from %d %d times: it reads a page of finished items again and again", seq, n)
			}
		}
		return v.Activated && v.RegistrationSeq == newReg && v.MailboxSeq >= afterSeq && !v.Reading
	})
	r.positionOf(r.ctx, "afterCopy durable", func(p native.NativePosition) bool {
		return p.MailboxSeq == afterSeq && p.Activated && p.RegistrationSeq == newReg
	})

	for _, cp := range host.copies.all()[beforeCopies:] {
		if cp.MailboxSubject == r.mailbox && cp.MailboxSeq <= seq2 {
			t.Fatalf("finished own copy %d went to Handle again in restarted view", cp.MailboxSeq)
		}
	}
	if !slices.ContainsFunc(host.copies.all()[beforeCopies:], func(c nativeclient.Copy) bool { return c.MailboxSeq == olderSeq }) {
		t.Fatalf("older copy %d never reached Handle in restarted view: %+v", olderSeq, host.copies.all()[beforeCopies:])
	}
	if !slices.ContainsFunc(host.copies.all()[beforeCopies:], func(c nativeclient.Copy) bool { return c.MailboxSeq == afterSeq }) {
		t.Fatalf("trailing copy %d never reached Handle after finished page: %+v", afterSeq, host.copies.all()[beforeCopies:])
	}
	var queuedReports int
	for _, g := range host.gaps.all() {
		if g.Kind == native.GapKindRepositoryWithheld && g.MailboxSeq == queuedMarkerSeq {
			queuedReports++
		}
	}
	if queuedReports != 1 {
		t.Fatalf("marker %d reported %d times, want 1 in restarted view: %+v", queuedMarkerSeq, queuedReports, host.gaps.all())
	}
	if point, known := r.activation(s); !known || point != pairMarkerSeq {
		t.Fatalf("activation (%d, %t), want pair marker %d", point, known, pairMarkerSeq)
	}
	durable.shownOnce(t, p1, p2, older, afterCopy)
	if n := readsFrom()[0]; n != 1 {
		t.Fatalf("merged reads from 0 = %d, want 1 (must not loop on first page of finished own items)", n)
	}
}
