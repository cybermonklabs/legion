cat > /tmp/fix9.diff <<'FIXEOF'
diff --git a/packages/envoy/internal/fanout/protocol/heads.go b/packages/envoy/internal/fanout/protocol/heads.go
index 1542b26eb3..4c83602047 100644
--- a/packages/envoy/internal/fanout/protocol/heads.go
+++ b/packages/envoy/internal/fanout/protocol/heads.go
@@ -2,6 +2,8 @@
 
 import (
 	"cmp"
+	"crypto/sha256"
+	"encoding/hex"
 	"errors"
 	"maps"
 	"slices"
@@ -136,8 +138,10 @@ type FollowState struct {
 	// Known is false where the context's state at P is unknown: a source at P is copied nowhere for
 	// it and counted context_lost.
 	Known bool
-	// Registered is whether the context was registered at P, and Scope its scope.
+	// Registered is whether the context was registered at P, Status its status there, empty for a
+	// context no head had spoken for, and Scope its scope.
 	Registered bool
+	Status     listenerwire.CatchupContextStatus
 	Scope      Scope
 	// Followed is the digest of each topic whose state at P is known and followed, in ascending
 	// order, and Texts the text of each digest the bucket holds.
@@ -238,16 +242,17 @@ func FollowStateAt(at uint64, inForce ContextState, known bool, later []Source) 
 	}
 	switch {
 	case len(effective) > 0:
-		f.Registered = effective[0].StatusBefore == listenerwire.CatchupStatusRegistered
+		f.Status = effective[0].StatusBefore
 	case mark != nil && mark.Lost == listenerwire.CatchupLostKept:
-		f.Registered = mark.Status == listenerwire.CatchupStatusRegistered
+		f.Status = mark.Status
 	case mark != nil:
 		return FollowState{Texts: texts}
 	case known && inForce.Status == StatusLost:
 		return FollowState{Texts: texts}
-	default:
-		f.Registered = known && inForce.Status == listenerwire.FanoutContextStatusRegistered
+	case known:
+		f.Status = listenerwire.CatchupContextStatus(inForce.Status)
 	}
+	f.Registered = f.Status == listenerwire.CatchupStatusRegistered
 	touched := map[string]bool{}
 	followed := map[string]bool{}
 	for _, head := range effective {
@@ -282,6 +287,55 @@ func FollowStateAt(at uint64, inForce ContextState, known bool, later []Source) 
 	return f
 }
 
+// RetainedState is the state the core holds of a context from the first retained source after at,
+// at a start below ENVOY_NOTIFICATIONS' first sequence (R6): its follow state at at (FollowStateAt),
+// read with inForce, the state the head key's value puts in force, as the state in force, and from
+// later, the context's head records the stream holds after at, each of which then takes effect at
+// its own position as the scan meets it (ApplyHead). A context unknown at at is lost, one
+// registered there holds a registration whose cut is at, and one retired there was retired at at;
+// ok is false for a context no registration had spoken for at at, which has no state. The change
+// in force is inForce's where no record of later names it; where one does, that change's own record
+// is among later and takes effect there, so the change in force is one no record names. The newest
+// head read is at the oldest epoch of later's records, so each of them is read in order.
+func RetainedState(at uint64, inForce ContextState, later []Source) (st ContextState, ok bool) {
+	f := FollowStateAt(at, inForce, true, later)
+	st = ContextState{
+		Change: inForce.Change, Revision: inForce.Revision, Epoch: inForce.Epoch, Parts: inForce.Parts,
+		Scope: f.Scope, Accepted: slices.Clone(inForce.Accepted), Follows: f.Followed, Absence: inForce.Absence,
+	}
+	for _, src := range later {
+		rec := src.Context
+		if rec == nil || src.Seq <= at {
+			continue
+		}
+		st.Epoch = min(st.Epoch, rec.Epoch)
+		if rec.Head != nil && rec.Head.Change.ID == inForce.Change {
+			st.Change = retainedChange(inForce.Change)
+		}
+	}
+	for _, digest := range f.Followed {
+		if text, ok := f.Texts[digest]; ok {
+			st.Topics = append(st.Topics, text)
+		}
+	}
+	switch {
+	case !f.Known:
+		st.Status = StatusLost
+	case f.Registered:
+		st.Status, st.Cut = listenerwire.FanoutContextStatusRegistered, at
+	case f.Status == listenerwire.CatchupStatusRetired:
+		st.Status, st.RetiredSeq = listenerwire.FanoutContextStatusRetired, at
+	default:
+		return ContextState{}, false
+	}
+	return st, true
+}
+
+func retainedChange(change string) string {
+	sum := sha256.Sum256([]byte("retained:" + change))
+	return hex.EncodeToString(sum[:16])
+}
+
 // ErrDecidedByAuthority refuses DecideAt a repository's event: the authority at the event's own
 // position decides it, which the backfill's authority read rebuilds from the records the stream
 // keeps, not the follow state alone.
diff --git a/packages/envoy/internal/fanout/scan/partition.go b/packages/envoy/internal/fanout/scan/partition.go
index d83bc3376d..5b2e9a9f07 100644
--- a/packages/envoy/internal/fanout/scan/partition.go
+++ b/packages/envoy/internal/fanout/scan/partition.go
@@ -42,7 +42,8 @@ type Partition struct {
 	client *bus.Client
 	// heads is the head-record adapter, reading envoy_context_records through client, of the epoch
 	// readHeads read last.
-	heads *store.HeadRecords
+	heads         *store.HeadRecords
+	bucketRestore uint64
 
 	owner     *store.Owner
 	cw        *store.CopyWriter
@@ -392,15 +393,24 @@ func (a *Acquisition) Close() { a.contender.Close(); a.p.Close() }
 // from then on; holds a damaged partition, storing nothing, until the damage ends and the owner
 // writes the key active (store.Owner.HoldDamaged); opens the copy writer, reads the epoch of the
 // bucket's source (readHeads), reads recovery from the checkpoint witnessed after the owner-key
-// CAS, decodes the joined state (readState); makes the core and, for partition 0, the authority
-// writer, which takes from that state's authority only the keys whose last records it proves at
-// its first pass (store.AuthorityWriter), and takes over its lead before the partition's first
-// decision (store.AuthorityWriter.TakeOver); stores the rebuild the recovery decided in the
-// partition's checkpoint (store.CopyWriter.StoreOpenRebuild) unless that checkpoint holds it
-// already; and starts the rebuild through the owner (store.CopyWriter.StartRebuild), which stores
-// the gap markers the recovery owes. A read that decides nothing (store.ErrUndecided) is made again
-// each retry interval, while the owner's liveness holds the partition. It answers the partition's
-// owner, whose rebuild RebuildStep goes on with.
+// CAS, decodes the joined state (readState); reads every head key of the partition
+// (store.Owner.ReadStartHeads) after a restore of envoy_context_records whose epoch no head of that
+// state names, and after a restart with no checkpoint or one below ENVOY_NOTIFICATIONS' first
+// sequence (store.Recovery.BelowFirst), and waits until each value it read has landed in
+// ENVOY_NOTIFICATIONS (store.StartHeads.Landed), its checkpoint holding the wait's start, kept from
+// an earlier owner's, while envoy_fanout_landing_wait_seconds{wait="start"} counts from it; after
+// such a restart then sets each context's state at the first retained source
+// (store.HeadRecords.StartState), keeping its absence clock, and drops the state of a context no
+// registration had spoken for there, while after a restore of the bucket it keeps its own state;
+// makes the core and, for partition 0, the authority writer, which takes from that state's
+// authority only the keys whose last records it proves at its first pass (store.AuthorityWriter),
+// and takes over its lead before the partition's first decision (store.AuthorityWriter.TakeOver);
+// stores the rebuild the recovery decided in the partition's checkpoint
+// (store.CopyWriter.StoreOpenRebuild) unless that checkpoint holds it already; and starts the
+// rebuild through the owner (store.CopyWriter.StartRebuild), which stores the gap markers the
+// recovery owes. A read that decides nothing (store.ErrUndecided) is made again each retry
+// interval, while the owner's liveness holds the partition. It answers the partition's owner, whose
+// rebuild RebuildStep goes on with.
 func (a *Acquisition) Activate(ctx context.Context) (*Partition, error) {
 	p := a.p
 	if p.running.Err() != nil {
@@ -452,6 +462,9 @@ func (a *Acquisition) Activate(ctx context.Context) (*Partition, error) {
 			return nil, err
 		}
 	}
+	if err := p.startHeads(ctx, rec, &state); err != nil {
+		return nil, err
+	}
 	p.saved = kept
 	state.Applied = rec.After
 	if p.core, err = protocol.New(protocol.Config{
@@ -506,24 +519,117 @@ func (p *Partition) storeOpenRebuild(ctx context.Context, rec *store.Recovery) e
 		p.storedOpen = open
 		return nil
 	}
-	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: rec.After.StreamID, SourceSeq: rec.After.Seq}
+	checkpoint, err := p.recoveredCheckpoint(ctx, rec)
+	if err != nil {
+		return err
+	}
+	checkpoint.OpenRebuild = open
+	if err := p.cw.StoreOpenRebuild(ctx, checkpoint); err != nil {
+		return err
+	}
+	p.storedOpen = open
+	return nil
+}
+
+func (p *Partition) recoveredCheckpoint(ctx context.Context, rec *store.Recovery) (listenerwire.FanoutCheckpoint, error) {
 	if rec.Checkpoint != nil {
-		checkpoint = *rec.Checkpoint
-	} else {
-		mailboxes, err := p.cw.MailboxStreamID(ctx)
-		if err != nil {
+		checkpoint := *rec.Checkpoint
+		checkpoint.StartWaitSince = time.Time{}
+		return checkpoint, nil
+	}
+	mailboxes, err := p.cw.MailboxStreamID(ctx)
+	if err != nil {
+		return listenerwire.FanoutCheckpoint{}, err
+	}
+	return listenerwire.FanoutCheckpoint{SourceStreamID: rec.After.StreamID, SourceSeq: rec.After.Seq, MailboxStreamID: mailboxes}, nil
+}
+
+func (p *Partition) startHeads(ctx context.Context, rec *store.Recovery, state *protocol.State) error {
+	var newest uint64
+	for _, st := range state.Contexts {
+		newest = max(newest, st.Epoch)
+	}
+	below := rec.BelowFirst()
+	if !below && p.bucketRestore <= newest {
+		return nil
+	}
+	var heads *store.StartHeads
+	for {
+		var err error
+		if heads, err = p.owner.ReadStartHeads(ctx, p.cfg.Partitions); err == nil {
+			break
+		}
+		if err = p.undecided(ctx, "the start's read of every head key", err); err != nil {
 			return err
 		}
-		checkpoint.MailboxStreamID = mailboxes
 	}
-	checkpoint.OpenRebuild = open
-	if err := p.cw.StoreOpenRebuild(ctx, checkpoint); err != nil {
+	if err := p.awaitStartLanding(ctx, rec, heads); err != nil || !below {
 		return err
 	}
-	p.storedOpen = open
+	for _, key := range heads.Keys {
+		ck := protocol.ContextKey{Session: key.Session, Context: key.Context}
+		for {
+			st, ok, err := p.heads.StartState(ctx, p.client, p.clock.Now, rec.Chain.Identity, key, rec.After.Seq)
+			if err == nil {
+				if !ok {
+					delete(state.Contexts, ck)
+					break
+				}
+				st.Absence = state.Contexts[ck].Absence
+				state.Contexts[ck] = st
+				break
+			}
+			if err = p.undecided(ctx, "the start's state of "+key.Session+"/"+key.Context+" at the first retained source", err); err != nil {
+				return err
+			}
+		}
+	}
 	return nil
 }
 
+func (p *Partition) awaitStartLanding(ctx context.Context, rec *store.Recovery, heads *store.StartHeads) error {
+	since := p.clock.Now()
+	if rec.Checkpoint != nil && !rec.Checkpoint.StartWaitSince.IsZero() {
+		since = rec.Checkpoint.StartWaitSince
+	}
+	partition := strconv.FormatUint(uint64(p.partition), 10)
+	waiting := false
+	for {
+		err := heads.Landed(ctx)
+		if err == nil {
+			break
+		}
+		if !errors.Is(err, store.ErrUndecided) {
+			return err
+		}
+		if !waiting {
+			p.log.Warn("the owner copies nothing until each head value its start read has landed", "since", since, "error", err)
+			if err := p.storeStartWait(ctx, rec, since); err != nil {
+				return err
+			}
+			waiting = true
+		}
+		p.cfg.LandingWait.Set(p.clock.Now().Sub(since).Seconds(), partition, LandingWaitStart)
+		if err := p.clock.Sleep(ctx, p.retryEvery()); err != nil {
+			return err
+		}
+	}
+	p.cfg.LandingWait.Set(0, partition, LandingWaitStart)
+	if !waiting {
+		return nil
+	}
+	return p.storeStartWait(ctx, rec, time.Time{})
+}
+
+func (p *Partition) storeStartWait(ctx context.Context, rec *store.Recovery, since time.Time) error {
+	checkpoint, err := p.recoveredCheckpoint(ctx, rec)
+	if err != nil {
+		return err
+	}
+	checkpoint.StartWaitSince = since
+	return p.cw.StoreOpenRebuild(ctx, checkpoint)
+}
+
 // StoreBoundary stores the rebuild's open rebuild with its boundary in the partition's checkpoint
 // (store.RebuildArm) where the checkpoint does not hold it yet: by a commit, or, at an activation
 // whose owner has settled no source past the rebuild's start and so commits nothing yet, by the
@@ -691,15 +797,20 @@ func (p *Partition) recoverInPlace(ctx context.Context) error {
 	return err
 }
 
-// readHeads makes the owner's head-record adapter of the epoch of the bucket's source now
-// (store.ReadContextEpoch): at its activation, and at each recovery in place, since the restore it
-// recovers from may have attached the next epoch's consumer.
+// readHeads makes the owner's head-record adapter of the epoch of the bucket's source now, and
+// keeps the epoch the bucket's latest restore began, 0 with none (store.ReadHeadEpochs): at its
+// activation, and at each recovery in place, since the restore it recovers from may have attached
+// the next epoch's consumer.
 func (p *Partition) readHeads(ctx context.Context) error {
-	epoch, err := store.ReadContextEpoch(ctx, p.client)
+	epochs, err := store.ReadHeadEpochs(ctx, p.client)
 	if err != nil {
 		return err
 	}
-	p.heads = store.NewHeadRecords(store.LeaderBucket{Client: p.client, Log: p.log, Unreadable: p.cfg.Unreadable}, epoch)
+	p.bucketRestore = 0
+	if epochs.Restored {
+		p.bucketRestore = epochs.First
+	}
+	p.heads = store.NewHeadRecords(store.LeaderBucket{Client: p.client, Log: p.log, Unreadable: p.cfg.Unreadable}, epochs.Last)
 	return nil
 }
 
diff --git a/packages/envoy/internal/fanout/store/heads.go b/packages/envoy/internal/fanout/store/heads.go
index 9907cdde16..840d5b50fa 100644
--- a/packages/envoy/internal/fanout/store/heads.go
+++ b/packages/envoy/internal/fanout/store/heads.go
@@ -182,12 +182,18 @@ func (h *HeadRecords) Epoch() uint64 { return h.epoch }
 func (h *HeadRecords) Epoch() uint64 { return h.epoch }
 
 // ReadContextEpoch is the epoch of the bucket's source an owner reads heads under: the newest whose
-// consumer ENVOY_NOTIFICATIONS's source of the bucket names, by catch-up's rule
+// consumer ENVOY_NOTIFICATIONS's source of the bucket names (ReadHeadEpochs). An owner reads it at
+// its activation and at each recovery in place, since the restore it recovers from may have
+// attached the next epoch's consumer.
+func ReadContextEpoch(ctx context.Context, client *bus.Client) (uint64, error) {
+	epochs, err := ReadHeadEpochs(ctx, client)
+	return epochs.Last, err
+}
+
+// ReadHeadEpochs is the epochs of the bucket's source whose records count, by catch-up's rule
 // (contextstate.HeadEpochOf), from the bucket's recovery records and ENVOY_NOTIFICATIONS' sources,
-// each read at its stream's leader, both reads sent together. An owner reads it at its activation
-// and at each recovery in place, since the restore it recovers from may have attached the next
-// epoch's consumer.
-func ReadContextEpoch(ctx context.Context, client *bus.Client) (uint64, error) {
+// each read at its stream's leader, both reads sent together.
+func ReadHeadEpochs(ctx context.Context, client *bus.Client) (contextstate.HeadEpochs, error) {
 	var bucket, notifications bus.StreamStatus
 	var bucketErr, notificationsErr error
 	var reads sync.WaitGroup
@@ -195,14 +201,14 @@ func ReadHeadEpochs(ctx context.Context, client *bus.Client) (contextstate.HeadE
 	reads.Go(func() { notifications, notificationsErr = client.StreamStatus(ctx, bus.Stream, "") })
 	reads.Wait()
 	if bucketErr != nil {
-		return 0, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, bucketErr)
+		return contextstate.HeadEpochs{}, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, bucketErr)
 	}
 	if notificationsErr != nil {
-		return 0, fmt.Errorf("store: read the source of %s: %w", bus.Stream, notificationsErr)
+		return contextstate.HeadEpochs{}, fmt.Errorf("store: read the source of %s: %w", bus.Stream, notificationsErr)
 	}
 	chain, err := listenerwire.DecodeRecoveryChain(ContextRecordsStream, bucket.ID, bucket.Metadata)
 	if err != nil {
-		return 0, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, err)
+		return contextstate.HeadEpochs{}, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, err)
 	}
 	sources := make([]contextstate.HeadSource, 0, len(notifications.Sources))
 	for _, source := range notifications.Sources {
@@ -210,9 +216,9 @@ func ReadHeadEpochs(ctx context.Context, client *bus.Client) (contextstate.HeadE
 	}
 	epochs, err := contextstate.HeadEpochOf(chain, sources)
 	if err != nil {
-		return 0, fmt.Errorf("store: %w", err)
+		return contextstate.HeadEpochs{}, fmt.Errorf("store: %w", err)
 	}
-	return epochs.Last, nil
+	return epochs, nil
 }
 
 // ContextHeadsConsumer is the name of epoch's durable consumer of the bucket's stream.
@@ -282,16 +288,16 @@ func (h *HeadRecords) sourced(ctx context.Context, header map[string][]string) (
 
 // Record is the record src, a message on a context's head subject, holds, for the core; nil where
 // the message is no record. known is the core's state of the context, whose scope and topic texts
-// need not be read again, nil for a context no head has spoken for. An error wrapping
-// ErrHeadRefused is a head the codec refuses, which the core takes as no record; any other error,
-// one wrapping ErrKeyUnavailable among them, is a read the bucket did not answer, for which the
-// caller holds src and reads again.
+// need not be read again, nil for a context no head has spoken for. A head the context takes copies
+// by needs every read; one that copies nothing reads what the bucket holds, for the follow state at
+// an earlier position. An error wrapping ErrHeadRefused is a head the codec refuses, which the core
+// takes as no record; any other error, one wrapping ErrKeyUnavailable among them, is a read the
+// bucket did not answer, for which the caller holds src and reads again.
 func (h *HeadRecords) Record(ctx context.Context, src protocol.Source, known *protocol.ContextState) (*protocol.ContextRecord, error) {
 	cls := protocol.Classify(src.Subject)
 	if cls.Class != protocol.ClassContextRecord {
 		return nil, fmt.Errorf("store: %s is no context's head subject", src.Subject)
 	}
-	sid, cid := cls.Session, cls.Context
 	at, ok, err := h.sourced(ctx, src.Header)
 	if err != nil || !ok {
 		return nil, err
@@ -305,8 +311,14 @@ func (h *HeadRecords) Record(ctx context.Context, src protocol.Source, known *pr
 		return nil, fmt.Errorf("%w: the head at %d of %s: %w", ErrHeadRefused, src.Seq, src.Subject, err)
 	}
 	rec.Head = &head
-	// A head the context takes copies by needs every read; one that copies nothing reads what the
-	// bucket holds, for the follow state at an earlier position.
+	if err := h.readHead(ctx, cls.Session, cls.Context, rec, known, fmt.Sprintf("the head at %d of %s", src.Seq, src.Subject)); err != nil {
+		return nil, err
+	}
+	return rec, nil
+}
+
+func (h *HeadRecords) readHead(ctx context.Context, sid, cid string, rec *protocol.ContextRecord, known *protocol.ContextState, what string) error {
+	head := rec.Head
 	needed := head.Status == listenerwire.CatchupStatusRegistered && head.Lost == ""
 	var texts map[string]string
 	var scope *protocol.Scope
@@ -318,8 +330,9 @@ func (h *HeadRecords) readHead(ctx context.Context, sid, cid string, rec *protoc
 		}
 	}
 	if scope == nil {
-		if scope, err = h.scope(ctx, sid, cid, head.Parts, needed, at.Revision); err != nil {
-			return nil, err
+		var err error
+		if scope, err = h.scope(ctx, sid, cid, head.Parts, needed, rec.Revision); err != nil {
+			return err
 		}
 	}
 	rec.Scope = scope
@@ -349,17 +362,73 @@ func (h *HeadRecords) readHead(ctx context.Context, sid, cid string, rec *protoc
 			rec.Texts[digest] = text
 			continue
 		}
-		text, ok, err := h.topic(ctx, sid, cid, digest, at.Revision)
+		text, ok, err := h.topic(ctx, sid, cid, digest, rec.Revision)
 		switch {
 		case err != nil:
-			return nil, err
+			return err
 		case ok:
 			rec.Texts[digest] = text
 		case required[digest]:
-			return nil, fmt.Errorf("store: the bucket holds no text of the topic %s that the head at %d of %s follows", digest, src.Seq, src.Subject)
-		}
-	}
-	return rec, nil
+			return fmt.Errorf("store: the bucket holds no text of the topic %s that %s follows", digest, what)
+		}
+	}
+	return nil
+}
+
+// StartState is the state the core holds of key's context, a head key the owner read at a start
+// below ENVOY_NOTIFICATIONS' first sequence (ReadStartHeads), from the first retained source after
+// at on (protocol.RetainedState): the head key's value, with its scope and topic texts read from the
+// bucket as Record reads a head's, as the state in force, and each head record of the context's
+// subject that ENVOY_NOTIFICATIONS, of identity, holds after at, read at its leader on client and
+// read as Record reads one. A registration's head is resolved as the owner resolves one it meets
+// (Resolve), so its confirmation, whose pair is at or before at, repeats the registration in force
+// there; one the resolver gives unavailable is taken by its own form, and the owner resolves it
+// when its scan meets it. ok is false for a key that holds no head and for a context that has no
+// state at at. A head or record the codec refuses is no record; any other read that fails answers
+// its error.
+func (h *HeadRecords) StartState(ctx context.Context, client *bus.Client, now func() time.Time, identity string, key HeadKey, at uint64) (protocol.ContextState, bool, error) {
+	if key.Head == nil {
+		return protocol.ContextState{}, false, nil
+	}
+	value := protocol.ContextRecord{Epoch: h.Epoch(), Revision: key.Revision, Head: key.Head}
+	if err := h.readHead(ctx, key.Session, key.Context, &value, nil, fmt.Sprintf("the head key of %s/%s at revision %d", key.Session, key.Context, key.Revision)); err != nil {
+		return protocol.ContextState{}, false, err
+	}
+	inForce, _ := protocol.ApplyHead(protocol.ContextState{}, false, value, at)
+	subject, err := native.ContextSubject(key.Session, key.Context)
+	if err != nil {
+		return protocol.ContextState{}, false, err
+	}
+	var later []protocol.Source
+	for from := at + 1; ; {
+		msg, err := client.NextBySubject(ctx, bus.Stream, subject, from)
+		if errors.Is(err, bus.ErrNoMessage) {
+			break
+		}
+		if err != nil {
+			return protocol.ContextState{}, false, fmt.Errorf("store: read the records of %s from %d at its leader: %w", subject, from, err)
+		}
+		from = msg.Sequence + 1
+		src := protocol.Source{StreamID: identity, Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data}
+		rec, err := h.Record(ctx, src, nil)
+		switch {
+		case errors.Is(err, ErrHeadRefused):
+			continue
+		case err != nil:
+			return protocol.ContextState{}, false, err
+		case rec == nil:
+			continue
+		}
+		if rec.IsRegistration() && rec.Head.Status == listenerwire.CatchupStatusRegistered && rec.Head.Lost == "" {
+			if err := h.Resolve(ctx, client, now, src, rec); err != nil && !errors.Is(err, ErrUnresolved) {
+				return protocol.ContextState{}, false, err
+			}
+		}
+		src.Context = rec
+		later = append(later, src)
+	}
+	st, ok := protocol.RetainedState(at, inForce, later)
+	return st, ok, nil
 }
 
 // ErrUnresolved is wrapped by HeadRecords.Resolve's error where the resolver gives a head's
@@ -887,6 +956,21 @@ func (l *HeadLanding) read(ctx context.Context) (uint64, error) {
 // or a later one, which proves every value written before the sync. ctx's end, the owner's stop,
 // and a read that fails end it with their error.
 func (l *HeadLanding) Await(ctx context.Context, keys []HeadKey) error {
+	need := l.need(keys)
+	if need == 0 {
+		return nil
+	}
+	for {
+		if landed, err := l.check(ctx, need); err != nil || landed {
+			return err
+		}
+		if err := l.a.o.clock.Sleep(ctx, headLandingPoll); err != nil {
+			return err
+		}
+	}
+}
+
+func (l *HeadLanding) need(keys []HeadKey) uint64 {
 	var need uint64
 	for _, key := range keys {
 		if key.Revision == 0 || l.restored && key.Revision <= l.restoredThrough {
@@ -894,36 +978,78 @@ func (l *HeadLanding) need(keys []HeadKey) uint64 {
 		}
 		need = max(need, key.Revision)
 	}
-	if need == 0 {
+	return need
+}
+
+func (l *HeadLanding) check(ctx context.Context, need uint64) (bool, error) {
+	if err := l.a.o.Err(); err != nil {
+		return false, err
+	}
+	newest, counted, err := l.sourced(ctx, native.ContextPrefix+">")
+	switch {
+	case err != nil:
+		return false, err
+	case counted && newest >= need:
+		return true, nil
+	case !counted && l.synced == 0:
+		return false, l.sync(ctx)
+	case l.synced > need:
+		synced, counted, err := l.sourced(ctx, native.ContextSyncSubject)
+		return err == nil && counted && synced >= l.synced, err
+	}
+	return false, nil
+}
+
+// StartHeads is a start's read of every head key of its owner's partition, and the landing of their
+// values in ENVOY_NOTIFICATIONS that the start waits for before it copies a source (R6).
+type StartHeads struct {
+	// Keys is every head key of the partition, in subject order (HeadAttempt.PartitionHeads).
+	Keys    []HeadKey
+	landing *HeadLanding
+	need    uint64
+}
+
+// ReadStartHeads reads every head key of the owner's partition of partitions at the bucket
+// stream's leader on the owner's storage connection (HeadAttempt.PartitionHeads), a bucket whose
+// stream does not exist holding none, and, where it read a key, the state their landing is decided
+// under (HeadAttempt.Landing). An owner reads them after a restore of the bucket, and after a
+// restart whose checkpoint is below ENVOY_NOTIFICATIONS' first sequence, before it copies a source.
+func (o *Owner) ReadStartHeads(ctx context.Context, partitions uint32) (*StartHeads, error) {
+	a := &HeadAttempt{o: o, h: o.h}
+	keys, err := a.PartitionHeads(ctx, o.cfg.Partition, partitions)
+	switch {
+	case errors.Is(err, bus.ErrNoStream):
+		return &StartHeads{}, nil
+	case err != nil:
+		return nil, err
+	}
+	s := &StartHeads{Keys: keys}
+	if len(keys) == 0 {
+		return s, nil
+	}
+	if s.landing, err = a.Landing(ctx); err != nil {
+		return nil, err
+	}
+	s.need = s.landing.need(keys)
+	return s, nil
+}
+
+// Landed answers nil once every value of Keys has landed in ENVOY_NOTIFICATIONS, by the landing
+// rule (HeadLanding.Await), and an error wrapping ErrUndecided while one has not, for the owner to
+// check again a retry interval later, the sync record put once where no record proves it. The
+// owner's stop and a read or put that fails answer their error.
+func (s *StartHeads) Landed(ctx context.Context) error {
+	if s.need == 0 {
 		return nil
 	}
-	for {
-		if err := l.a.o.Err(); err != nil {
-			return err
-		}
-		newest, counted, err := l.sourced(ctx, native.ContextPrefix+">")
-		switch {
-		case err != nil:
-			return err
-		case counted && newest >= need:
-			return nil
-		case !counted && l.synced == 0:
-			if err := l.sync(ctx); err != nil {
-				return err
-			}
-		case l.synced > need:
-			synced, counted, err := l.sourced(ctx, native.ContextSyncSubject)
-			if err != nil {
-				return err
-			}
-			if counted && synced >= l.synced {
-				return nil
-			}
-		}
-		if err := l.a.o.clock.Sleep(ctx, headLandingPoll); err != nil {
-			return err
-		}
+	landed, err := s.landing.check(ctx, s.need)
+	switch {
+	case err != nil:
+		return err
+	case !landed:
+		return fmt.Errorf("%w: a head value the start read, at revision %d or below, has not landed in %s", ErrUndecided, s.need, bus.Stream)
 	}
+	return nil
 }
 
 func (l *HeadLanding) landed(ctx context.Context) (bool, error) {
diff --git a/packages/envoy/internal/fanout/store/recovery.go b/packages/envoy/internal/fanout/store/recovery.go
index 2f9569c206..76db86077a 100644
--- a/packages/envoy/internal/fanout/store/recovery.go
+++ b/packages/envoy/internal/fanout/store/recovery.go
@@ -158,6 +158,7 @@ type Recovery struct {
 	sourceGap int
 	open      *listenerwire.FanoutOpenRebuild
 	waitSince time.Time
+	below     bool
 }
 
 // OpenRebuild is the rebuild the recovery decided from a restore, as the partition's checkpoint
@@ -168,13 +169,20 @@ type Recovery struct {
 // ended, each with the last source the rebuild has settled as its progress.
 func (r *Recovery) OpenRebuild() *listenerwire.FanoutOpenRebuild { return r.open }
 
+// BelowFirst reports whether ENVOY_NOTIFICATIONS no longer holds its first source, and the
+// partition has no checkpoint or the recovered checkpoint is below the stream's first sequence: the
+// owner then reads every head key of its partition (Owner.ReadStartHeads) and sets each context's
+// state at the first retained source (HeadRecords.StartState) before it copies a source.
+func (r *Recovery) BelowFirst() bool { return r.below }
+
 // StoreOpenRebuild commits checkpoint, the partition's checkpoint as the owner's activation
-// recovered it, carrying the rebuild the recovery decided (Recovery.OpenRebuild), as a state batch
+// recovered it, carrying the rebuild the recovery decided (Recovery.OpenRebuild) or the start of
+// the start's wait for its head values to land (FanoutCheckpoint.StartWaitSince), as a state batch
 // of the checkpoint alone, before the rebuild's first marker: an owner that recovers the partition
-// before the rebuild passes its boundary, on any replica, finds the decision there. The checkpoint
-// names the position before the restore, so the batch sets no floor for the owner's Advance, whose
-// first checkpoint names the rebuild's end. It refuses once the owner has advanced, and a batch
-// that fails answers as Owner.Checkpoint's does.
+// before the rebuild passes its boundary, or before the wait ends, on any replica, finds them
+// there. The checkpoint names the position before the restore, so the batch sets no floor for the
+// owner's Advance, whose first checkpoint names the rebuild's end. It refuses once the owner has
+// advanced, and a batch that fails answers as Owner.Checkpoint's does.
 func (w *CopyWriter) StoreOpenRebuild(ctx context.Context, checkpoint listenerwire.FanoutCheckpoint) error {
 	o := w.owner
 	o.mu.Lock()
@@ -330,6 +338,7 @@ func (w *CopyWriter) recoverFrom(ctx context.Context, streams recoveryStreams, t
 		restored = true
 		rec.Restores = append(rec.Restores, link)
 	}
+	rec.below = floor > 0 && (checkpoint == nil || rec.After.Seq < floor)
 	if rec.After.Seq < floor {
 		rec.Gaps = append(rec.Gaps, retentionGap(source.Identity, rec.After.Seq+1))
 		rec.After.Seq = floor
FIXEOF
NEW='TestARestartBelowTheFirstSequenceSetsEachContextAtTheFirstRetainedSource|TestAStartBelowTheFirstSequenceCopiesNothingUntilItsHeadValuesLand|TestABucketRestoreReadsEveryHeadKeyBeforeACopy'
git apply -R /tmp/fix9.diff || { echo "remote-go-test: the fix does not reverse"; exit 3; }
echo "remote-go-test: red phase, production code without part (9)"
go -C packages/envoy test -tags natslive -count=1 -timeout 900s -v -run "^(${NEW})\$" ./internal/fanout/scan/
echo "remote-go-test: exit-red $?"
git apply /tmp/fix9.diff || { echo "remote-go-test: the fix does not apply again"; exit 3; }
echo "remote-go-test: green phase"
go -C packages/envoy test -tags natslive -count=1 -timeout 3000s -v ./internal/fanout/protocol/ ./internal/fanout/store/ ./internal/fanout/scan/ ./internal/fanout/router/ ./internal/fanout/service/ ./internal/fanout/replay/
echo "remote-go-test: exit-green $?"
