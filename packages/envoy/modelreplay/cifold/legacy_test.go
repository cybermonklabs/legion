package cifold

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
)

// The build before's writes of a pull request's record, on the real CI bucket without this build's
// evidence bucket or head Writer.MarkVerified:
//
//   - legacyWrite: a Store with no evidence bucket (rig.main) folds the webhook by applyCheckRun,
//     dropping Ext and stamping schema 1, as the build before does (evidence_bridge_test.go,
//     mainFold).
//   - legacyCarryMasked: frozen main-shaped MarkVerified (verify.go at 843acbaa181a3a27152f30c7c6799c7d97766d39),
//     which reads the record into main's State (without Ext), stamps VerifiedRev and VerifiedStream
//     and schema 1, and writes it back at the revision read, as rewriteAsEarlierRelease does.
//   - legacyObserve: frozen main's reclaim-only pass on a claimed record, or ClaimSettlement and
//     MarkSettled on an unclaimed one (cistore.go at 843acbaa181a3a27152f30c7c6799c7d97766d39).
//     Both write main's State (schema 1, no Ext); only reclaim advances generation.

// mainSchema is the build before's recordSchema (cistore.go at 843acbaa181a3a27152f30c7c6799c7d97766d39).
const mainSchema = 1

// legacyPublication is one settlement main's summary loop published on its own channel.
type legacyPublication struct {
	generation uint64
	id         int64
	conclusion string
}

// recordKey is pull request p's key in the CI state bucket.
func recordKey(p int64) string {
	return cistore.Key(replayHead.Owner, replayHead.Repo, strconv.FormatInt(p, 10), replayHead.SHA)
}

// rawState reads pull request p's record directly from the CI bucket: its decoded State, its raw
// JSON map (so ext's absence on the wire is checked directly, not only through a nil pointer), and
// its KV revision.
func (r *rig) rawState(p int64) (cistore.State, map[string]json.RawMessage, uint64, error) {
	ctx, cancel := call()
	defer cancel()
	entry, err := r.records.Get(ctx, recordKey(p))
	if err != nil {
		return cistore.State{}, nil, 0, err
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return cistore.State{}, nil, 0, fmt.Errorf("decode pull request %d's record: %w", p, err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		return cistore.State{}, nil, 0, fmt.Errorf("decode pull request %d's wire record: %w", p, err)
	}
	return st, wire, entry.Revision(), nil
}

// ciStreamIdentity is the CI state bucket's backing stream's creation time in Unix nanoseconds,
// which MarkVerified writes as VerifiedStream (verify.go, streamIdentity).
func (r *rig) ciStreamIdentity() (int64, error) {
	ctx, cancel := call()
	defer cancel()
	stream, err := r.js.Stream(ctx, "KV_"+cievidence.BucketName)
	if err != nil {
		return 0, err
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return 0, err
	}
	return info.Created.UnixNano(), nil
}

// assertMainWire reports where pull request p's record in the CI bucket does not have the build
// before's shape: schema 1 and no `ext` key on the wire.
func (r *rig) assertMainWire(p int64) (cistore.State, uint64, error) {
	st, wire, rev, err := r.rawState(p)
	if err != nil {
		return cistore.State{}, 0, err
	}
	if st.Schema != mainSchema {
		return cistore.State{}, 0, fmt.Errorf("pull request %d's legacy record has schema %d, want %d", p, st.Schema, mainSchema)
	}
	if _, hasExt := wire["ext"]; hasExt || st.Ext != nil {
		return cistore.State{}, 0, fmt.Errorf("pull request %d's legacy record still carries ext: %s", p, wire["ext"])
	}
	return st, rev, nil
}

// legacyWrite folds observation o into pull request p through rig.main (a Store with no evidence
// bucket), and verifies that the evidence bucket took no write and the record has main's shape.
func (r *replay) legacyWrite(p int64, o modelObservation) error {
	beforeHead, err := r.head()
	if err != nil {
		return err
	}
	ctx, cancel := call()
	err = r.main.Record(ctx, observationOf(o.ID, modelRunState{Status: o.Status, Conclusion: o.Conclusion}, strconv.FormatInt(p, 10), r.prev.GitHub.Shared))
	cancel()
	if err != nil {
		return fmt.Errorf("legacyWrite(%d, %+v): %w", p, o, err)
	}
	if _, _, err := r.assertMainWire(p); err != nil {
		return fmt.Errorf("legacyWrite(%d, %+v): %w", p, o, err)
	}
	afterHead, err := r.head()
	if err != nil {
		return err
	}
	if afterHead.frontier != beforeHead.frontier {
		return fmt.Errorf("legacyWrite(%d, %+v) wrote the evidence bucket: frontier %d, then %d", p, o, beforeHead.frontier, afterHead.frontier)
	}
	return nil
}

// legacyCarryMasked reproduces frozen main's MarkVerified (verify.go at 843acbaa181a3a27152f30c7c6799c7d97766d39)
// directly on the CI bucket by conditional KV Update: it drops Ext, sets Schema 1 and bumps
// VerifiedRev and VerifiedStream, leaving generation and checks untouched, and asserts moved KV
// revision, unchanged generation and primary check entries, schema 1, ext absent and zero new
// evidence input. It never calls head Writer.MarkVerified, update or sealRecord.
func (r *replay) legacyCarryMasked(p int64) error {
	beforeHead, err := r.head()
	if err != nil {
		return err
	}
	before, _, rev, err := r.rawState(p)
	if err != nil {
		return fmt.Errorf("legacyCarryMasked(%d): read record: %w", p, err)
	}
	if len(before.Checks) == 0 && len(before.Suites) == 0 && len(before.Statuses) == 0 {
		return fmt.Errorf("legacyCarryMasked(%d): the record holds no checks", p)
	}
	stream, err := r.ciStreamIdentity()
	if err != nil {
		return fmt.Errorf("legacyCarryMasked(%d): read CI stream identity: %w", p, err)
	}
	next := before
	next.Ext = nil
	next.Schema = mainSchema
	next.VerifiedStream = stream
	next.VerifiedRev = max(next.VerifiedRev+1, rev)
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	ctx, cancel := call()
	written, err := r.records.Update(ctx, recordKey(p), raw, rev)
	cancel()
	if err != nil {
		return fmt.Errorf("legacyCarryMasked(%d): conditional KV rewrite: %w", p, err)
	}
	if written <= rev {
		return fmt.Errorf("legacyCarryMasked(%d): KV revision did not move (%d -> %d)", p, rev, written)
	}
	after, afterRev, err := r.assertMainWire(p)
	if err != nil {
		return fmt.Errorf("legacyCarryMasked(%d): %w", p, err)
	}
	if afterRev != written {
		return fmt.Errorf("legacyCarryMasked(%d): read revision %d after write %d", p, afterRev, written)
	}
	if after.Generation != before.Generation || !reflect.DeepEqual(after.Checks, before.Checks) {
		return fmt.Errorf("legacyCarryMasked(%d): moved generation (%d -> %d) or checks (%+v -> %+v)",
			p, before.Generation, after.Generation, before.Checks, after.Checks)
	}
	afterHead, err := r.head()
	if err != nil {
		return err
	}
	if afterHead.frontier != beforeHead.frontier {
		return fmt.Errorf("legacyCarryMasked(%d) wrote the evidence bucket: frontier %d, then %d", p, beforeHead.frontier, afterHead.frontier)
	}
	return nil
}

// legacyObserve reproduces frozen main's native summary pass directly on the raw KV. A claimed
// record is reclaimed (+1 generation, clear claim, drop Ext); its cached generation then fails
// ClaimSettlement's CAS, so that pass publishes nothing. An unclaimed ready record claims,
// publishes to main's own channel and marks at its unchanged generation. Settled/overflowed
// records are refused, as main's due and readiness checks require. No head-store transition,
// update or sealRecord compatibility path substitutes for these frozen conditional KV writes.
func (r *replay) legacyObserve(p int64) error {
	beforeHead, err := r.head()
	if err != nil {
		return err
	}
	st, _, rev, err := r.rawState(p)
	if err != nil {
		return fmt.Errorf("legacyObserve(%d): read record: %w", p, err)
	}
	check, ok := st.Checks[checkName]
	if !ok || check.Status != "completed" || uint64(check.CheckRunID) == 0 {
		return fmt.Errorf("legacyObserve(%d): record checks %+v are not ready for main's claim", p, st.Checks)
	}
	if st.Overflowed || st.SettledEmitted {
		return fmt.Errorf("legacyObserve(%d): main refuses a record with overflowed=%t settled_emitted=%t claim=%+v (generation %d)",
			p, st.Overflowed, st.SettledEmitted, st.Claim, st.Generation)
	}
	r.virtual.advance(beforePass)
	if st.Claim != nil {
		next := st
		next.Claim = nil
		next.Generation++
		next.Ext = nil
		next.Schema = mainSchema
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		ctx, cancel := call()
		written, err := r.records.Update(ctx, recordKey(p), raw, rev)
		cancel()
		if err != nil {
			return fmt.Errorf("legacyObserve(%d): main reclaim: %w", p, err)
		}
		after, afterRev, err := r.assertMainWire(p)
		if err != nil {
			return fmt.Errorf("legacyObserve(%d): %w", p, err)
		}
		if written <= rev || afterRev != written || !reflect.DeepEqual(after, next) {
			return fmt.Errorf("legacyObserve(%d): reclaim revision %d -> %d (read %d), state %+v, want %+v", p, rev, written, afterRev, after, next)
		}
		afterHead, err := r.head()
		if err != nil {
			return err
		}
		if afterHead.frontier != beforeHead.frontier {
			return fmt.Errorf("legacyObserve(%d) reclaim wrote the evidence bucket: frontier %d, then %d", p, beforeHead.frontier, afterHead.frontier)
		}
		return nil
	}
	claimed := st
	claimed.Ext = nil
	claimed.Schema = mainSchema
	hash := claimed.Hash()
	claimed.Claim = &cistore.SettlementClaim{Hash: hash, Generation: claimed.Generation, ClaimedAt: r.virtual.now().UnixMilli()}
	rawClaim, err := json.Marshal(claimed)
	if err != nil {
		return err
	}
	ctx, cancel := call()
	claimRev, err := r.records.Update(ctx, recordKey(p), rawClaim, rev)
	cancel()
	if err != nil {
		return fmt.Errorf("legacyObserve(%d): main claim: %w", p, err)
	}
	r.legacyPublished[p] = &legacyPublication{
		generation: claimed.Generation,
		id:         int64(check.CheckRunID),
		conclusion: check.Conclusion,
	}
	marked := claimed
	marked.EmittedCount++
	marked.SettledEmitted = true
	marked.Claim = nil
	rawMark, err := json.Marshal(marked)
	if err != nil {
		return err
	}
	ctx, cancel = call()
	_, err = r.records.Update(ctx, recordKey(p), rawMark, claimRev)
	cancel()
	if err != nil {
		return fmt.Errorf("legacyObserve(%d): main mark: %w", p, err)
	}
	if _, _, err := r.assertMainWire(p); err != nil {
		return fmt.Errorf("legacyObserve(%d): %w", p, err)
	}
	r.emittedCount[p]++
	afterHead, err := r.head()
	if err != nil {
		return err
	}
	if afterHead.frontier != beforeHead.frontier {
		return fmt.Errorf("legacyObserve(%d) wrote the evidence bucket: frontier %d, then %d", p, beforeHead.frontier, afterHead.frontier)
	}
	return nil
}
