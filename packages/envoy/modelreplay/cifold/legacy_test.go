package cifold

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The build before's writes of a pull request's record, on the real CI bucket without this build's
// evidence bucket or head Writer.MarkVerified:
//
//   - legacyWrite: frozen main's marked webhook fold and time-free seal, on the real KV record,
//     ignoring Ext on both sides of its hash and writing schema 1 without Ext or a concluded run.
//   - legacyCarryMasked: frozen main-shaped MarkVerified (verify.go at 843acbaa181a3a27152f30c7c6799c7d97766d39),
//     which reads the record into main's State (without Ext or a check's concluded run), stamps
//     VerifiedRev and VerifiedStream and schema 1, and writes it back at the revision read, as
//     rewriteAsEarlierRelease does.
//   - legacyObserve: frozen main's reclaim-only pass on a claimed record, or ClaimSettlement and
//     MarkSettled on an unclaimed one (cistore.go at 843acbaa181a3a27152f30c7c6799c7d97766d39).
//     Both write main's State (schema 1, no Ext, no concluded run); only reclaim advances generation.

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
// before's shape: schema 1, and no `ext` key or `concluded` key of a check on the wire.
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
	var checks map[string]map[string]json.RawMessage
	if err := json.Unmarshal(wire["checks"], &checks); err != nil {
		return cistore.State{}, 0, fmt.Errorf("decode pull request %d's wire checks: %w", p, err)
	}
	for name, check := range checks {
		if concluded, kept := check["concluded"]; kept || st.Checks[name].Concluded != (cistore.ConcludedRun{}) {
			return cistore.State{}, 0, fmt.Errorf("pull request %d's legacy record still keeps %s's concluded run: %s", p, name, concluded)
		}
	}
	return st, rev, nil
}

// withoutConcluded is checks as the frozen writer writes back the record it read: its Check
// declares no Concluded, so each check's concluded run goes with the read.
func withoutConcluded(checks map[string]cistore.Check) map[string]cistore.Check {
	if checks == nil {
		return nil
	}
	dropped := make(map[string]cistore.Check, len(checks))
	for name, check := range checks {
		check.Concluded = cistore.ConcludedRun{}
		dropped[name] = check
	}
	return dropped
}

// frozenMainCheck and frozenMainState are the record shape of
// 843acbaa181a3a27152f30c7c6799c7d97766d39:packages/envoy/internal/cistore/cistore.go:92-266.
// Suite, Status and SettlementClaim have the same fields in this build. The rig writes numeric
// check-run ids only; no head-build State or Ext participates in the old writer's transition.
type frozenMainCheck struct {
	Name        string `json:"name,omitempty"`
	CheckRunID  uint64 `json:"check_run_id,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	MergeWindow bool   `json:"merge_window,omitempty"`
	URL         string `json:"url"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	ObservedAt  string `json:"observed_at"`
}

type frozenMainState struct {
	Owner          string                     `json:"owner"`
	Repo           string                     `json:"repo"`
	Number         string                     `json:"number"`
	SHA            string                     `json:"sha"`
	Checks         map[string]frozenMainCheck `json:"checks"`
	Suites         map[string]cistore.Suite   `json:"suites"`
	Statuses       map[string]cistore.Status  `json:"statuses,omitempty"`
	LastEventAt    int64                      `json:"last_event_at"`
	Generation     uint64                     `json:"generation"`
	EmittedCount   uint64                     `json:"emitted_count"`
	SettledEmitted bool                       `json:"settled_emitted"`
	Claim          *cistore.SettlementClaim   `json:"claim,omitempty"`
	SettledHash    string                     `json:"settled_hash,omitempty"`
	Overflowed     bool                       `json:"overflowed,omitempty"`
	Webhook        bool                       `json:"webhook,omitempty"`
	WebhookAt      int64                      `json:"webhook_at,omitempty"`
	Schema         int                        `json:"schema,omitempty"`
	VerifiedRev    uint64                     `json:"verified_rev,omitempty"`
	VerifiedStream int64                      `json:"verified_stream,omitempty"`
	VerifyStopped  string                     `json:"verify_stopped,omitempty"`
	VerifyStops    int                        `json:"verify_stops,omitempty"`
	VerifyRetryAt  int64                      `json:"verify_retry_at,omitempty"`
}

// hash copies frozen main's snapshot/Hash (cistore.go:362-397). Times and Ext enter neither hash.
func (s frozenMainState) hash() string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(s.Checks)) {
		check := s.Checks[name]
		h.Write([]byte("check\x00" + name + "\x00" + strconv.FormatUint(check.CheckRunID, 10) + "\x00" + check.Status + "\x00" + check.Conclusion + "\x01"))
	}
	for _, id := range slices.Sorted(maps.Keys(s.Suites)) {
		suite := s.Suites[id]
		h.Write([]byte("suite\x00" + id + "\x00" + suite.AppID + "\x00" + suite.Status + "\x00" + suite.Conclusion + "\x01"))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Statuses)) {
		h.Write([]byte("status\x00" + name + "\x00" + s.Statuses[name].State + "\x01"))
	}
	var snapshot [sha256.Size]byte
	h.Sum(snapshot[:0])
	return hex.EncodeToString(snapshot[:])
}

// frozenMainMayReplace copies observationMayReplace and statusRank (cistore.go:1373-1404).
// Unlike the model mirror, it parses the actual wire times.
func frozenMainMayReplace(incomingAt, storedAt, incomingStatus, storedStatus string) bool {
	incoming, incomingErr := time.Parse(time.RFC3339, incomingAt)
	stored, storedErr := time.Parse(time.RFC3339, storedAt)
	switch {
	case incomingErr == nil && storedErr == nil:
		if incoming.Before(stored) {
			return false
		}
		if incoming.After(stored) {
			return true
		}
		return incomingStatus == "completed" || storedStatus != "completed"
	case incomingErr != nil && storedErr == nil:
		return false
	default:
		return true
	}
}

// frozenMainApplyCheckRun copies applyCheckRun, checkRunIDIsOlder and rearm
// (cistore.go:1196-1236,1357-1371,1406-1408), including the App-only and MergeWindow rules.
func frozenMainApplyCheckRun(st *frozenMainState, observation contracts.CIObservation, now int64) bool {
	if st.Checks == nil {
		st.Checks = map[string]frozenMainCheck{}
	}
	key := observation.CheckName
	current, held := st.Checks[key]
	if held && (observation.CheckRunID < current.CheckRunID ||
		observation.CheckRunID == current.CheckRunID &&
			!frozenMainMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, current.Status)) {
		return false
	}
	next := frozenMainCheck{
		Name: observation.CheckName, CheckRunID: observation.CheckRunID, AppID: observation.AppID,
		URL: observation.URL, Status: observation.Status, Conclusion: observation.Conclusion,
		ObservedAt: observation.ObservedAt,
	}
	if held {
		if current.CheckRunID == next.CheckRunID {
			next.MergeWindow = current.MergeWindow
		}
		if current == next {
			return false
		}
		withApp := current
		withApp.AppID = next.AppID
		if withApp == next {
			st.Checks[key] = next
			return true
		}
	}
	st.Checks[key] = next
	if st.SettledEmitted || st.Claim != nil && st.Claim.Generation == st.Generation {
		st.Generation++
		st.SettledEmitted = false
	}
	st.SettledHash = ""
	st.LastEventAt = now
	return true
}

// legacyWrite reproduces frozen main's Record/marked(byWebhook) (cistore.go:736-759,1152-1156)
// and write/sealRecord (write.go:108-154,175-182) at the read revision. The bounded two-run rig
// never reaches main's record/settlement size limits. One leaf makes at most one KV write.
func (r *replay) legacyWrite(p int64, o modelObservation) error {
	beforeHead, err := r.head()
	if err != nil {
		return err
	}
	ctx, cancel := call()
	defer cancel()
	entry, err := r.records.Get(ctx, recordKey(p))
	var rev uint64
	st := frozenMainState{Owner: replayHead.Owner, Repo: replayHead.Repo, Number: strconv.FormatInt(p, 10), SHA: replayHead.SHA}
	switch {
	case err == nil:
		rev = entry.Revision()
		if err := json.Unmarshal(entry.Value(), &st); err != nil {
			return fmt.Errorf("legacyWrite(%d): decode frozen main record: %w", p, err)
		}
	case errors.Is(err, jetstream.ErrKeyNotFound):
	default:
		return fmt.Errorf("legacyWrite(%d): read record: %w", p, err)
	}
	hash, generation := st.hash(), st.Generation
	set := !st.Webhook
	st.Webhook = true
	observation := observationOf(o.ID, modelRunState{Status: o.Status, Conclusion: o.Conclusion}, st.Number, r.prev.GitHub.Shared)
	if !frozenMainApplyCheckRun(&st, observation, r.virtual.now().UnixMilli()) && !set {
		return nil
	}
	st.WebhookAt = r.virtual.now().UnixMilli()
	if rev != 0 && st.hash() != hash {
		st.SettledHash = ""
		if st.Generation == generation {
			st.Generation++
		}
	}
	st.Schema = mainSchema
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	var written uint64
	if rev == 0 {
		written, err = r.records.Create(ctx, recordKey(p), raw)
	} else {
		written, err = r.records.Update(ctx, recordKey(p), raw, rev)
	}
	if err != nil {
		return fmt.Errorf("legacyWrite(%d, %+v): conditional KV write: %w", p, o, err)
	}
	if _, afterRev, err := r.assertMainWire(p); err != nil {
		return fmt.Errorf("legacyWrite(%d, %+v): %w", p, o, err)
	} else if afterRev != written || written <= rev {
		return fmt.Errorf("legacyWrite(%d): revision %d -> %d, read back %d", p, rev, written, afterRev)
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
// directly on the CI bucket by conditional KV Update: it drops Ext and each check's concluded run,
// sets Schema 1 and bumps VerifiedRev and VerifiedStream, leaving generation and every field that
// build knew untouched, and asserts moved KV revision, exactly that record read back, schema 1, ext
// and concluded absent and zero new evidence input. It never calls head Writer.MarkVerified, update
// or sealRecord.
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
	next.Checks = withoutConcluded(before.Checks)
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
	if after.Generation != before.Generation || !reflect.DeepEqual(after, next) {
		return fmt.Errorf("legacyCarryMasked(%d): moved generation (%d -> %d) or a field the build before knew: wrote %+v, read %+v",
			p, before.Generation, after.Generation, next, after)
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
// record is reclaimed (+1 generation, clear claim, drop Ext and each concluded run); its cached
// generation then fails ClaimSettlement's CAS, so that pass publishes nothing. An unclaimed ready
// record claims at frozen main's hash, publishes to main's own channel and marks at its unchanged
// generation, with neither Ext nor a concluded run. Settled/overflowed records are refused, as
// main's due and readiness checks require. No head-store transition, update or sealRecord
// compatibility path substitutes for these frozen conditional KV writes.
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
		next.Checks = withoutConcluded(st.Checks)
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
	claimed.Checks = withoutConcluded(st.Checks)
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

// TestFrozenMainClassOnlyWriteDropsExtWithoutRearming exercises the hash boundary the former
// no-evidence Store proxy got wrong: Ext disappears, but frozen main never hashed it.
func TestFrozenMainClassOnlyWriteDropsExtWithoutRearming(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		name := "frozen-main"
		if proxy {
			name = "old-proxy-negative-control"
		}
		t.Run(name, func(t *testing.T) {
			r := &replay{rig: newRig(t), prev: modelState{GitHub: modelGitHub{Shared: true}}}
			// Run 1's unresolved completion masks queued run 2 in progress without a time.
			// Run 1 remains in OtherRuns, so the head-build hash includes it.
			for i, o := range []modelObservation{
				{ID: 1, Status: statusCompleted, Conclusion: conclusionSuccess},
				{ID: 1, Status: statusCompleted, Conclusion: conclusionFailure},
				{ID: 2, Status: statusQueued, Conclusion: conclusionNone},
			} {
				ctx, cancel := call()
				err := r.store.Record(ctx, observationOf(o.ID, modelRunState{Status: o.Status, Conclusion: o.Conclusion}, "1", true))
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					// The three setup changes use the rig's unchanged two revision slots.
					// Acknowledge the first now, before measuring the legacy write.
					var pending *pendingSend
					select {
					case pending = <-r.gate.calls:
					case <-time.After(stepWait):
						t.Fatal("no revision send for the fixture's first observation")
					}
					pending.decide <- sendPublish
					<-pending.done
					if err := within("acknowledge the fixture's first revision", func() (bool, error) {
						h, err := r.head()
						return h.acked() >= pending.revision.Seq, err
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			// The loop's next send writes the head's sending state before it waits in the gate, so
			// only once it waits does the legacy write alone own the evidence frontier measured below.
			select {
			case <-r.gate.calls:
			case <-time.After(stepWait):
				t.Fatal("no revision send for the fixture's later observations")
			}
			before, _, rev, err := r.rawState(1)
			if err != nil {
				t.Fatal(err)
			}
			primary := before.Checks[checkName]
			if before.Schema != 2 || before.Ext == nil || len(before.Ext.OtherRuns) != 1 ||
				before.Claim != nil || before.SettledEmitted || uint64(primary.CheckRunID) != 2 ||
				primary.Status != "in_progress" || primary.Conclusion != "" || primary.ObservedAt != "" {
				t.Fatalf("class-only fixture is not an unclaimed, unsettled derived masked queued run with OtherRuns: %+v", before)
			}
			head, err := r.head()
			if err != nil {
				t.Fatal(err)
			}
			incoming := modelObservation{ID: 2, Status: statusInProgress, Conclusion: conclusionNone}
			if proxy {
				// This is the removed proxy itself, not a hand-adjusted generation: its before
				// hash includes OtherRuns and its post-withoutExt hash does not.
				ctx, cancel := call()
				main, err := cistore.Open(ctx, r.conn, r.logger, cistore.WithReplicas(1), cistore.WithTTL(time.Hour),
					cistore.WithClock(r.virtual.stamps()))
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(main.StopWatch)
				ctx, cancel = call()
				err = main.Record(ctx, observationOf(2, modelRunState{Status: statusInProgress}, "1", true))
				cancel()
				if err != nil {
					t.Fatal(err)
				}
			} else if err := r.legacyWrite(1, incoming); err != nil {
				t.Fatal(err)
			}
			after, afterRev, err := r.assertMainWire(1)
			if err != nil {
				t.Fatal(err)
			}
			if afterRev != rev+1 {
				t.Errorf("record revision %d -> %d, want exactly one KV write", rev, afterRev)
			}
			if got := after.Checks[checkName]; got.CheckRunID != primary.CheckRunID || got.Status != primary.Status ||
				got.Conclusion != primary.Conclusion || got.ObservedAt != startedAt(2).Format(time.RFC3339) {
				t.Errorf("write was not primary class-only: %+v -> %+v", primary, got)
			}
			afterHead, err := r.head()
			if err != nil {
				t.Fatal(err)
			}
			if afterHead.frontier != head.frontier {
				t.Errorf("evidence frontier %d -> %d, want no evidence write", head.frontier, afterHead.frontier)
			}
			var generationErr error
			if after.Generation != before.Generation {
				generationErr = fmt.Errorf("class-only legacy write moved generation %d -> %d", before.Generation, after.Generation)
			}
			if proxy {
				if generationErr == nil || after.Generation != before.Generation+1 {
					t.Fatalf("old proxy control did not fail the unchanged-generation assertion once: before %d, after %d", before.Generation, after.Generation)
				}
				t.Logf("negative control rejected as intended: %v", generationErr)
			} else if generationErr != nil {
				t.Fatal(generationErr)
			}
		})
	}
}

// The frozen writers that read a record through this build's State keep no concluded run. A skipped
// primary above a failed run is the one record of this rig that holds a concluded run under a
// completed primary, which legacyObserve needs; the model reaches no such record.
func TestAFrozenWriteKeepsNoConcludedRun(t *testing.T) {
	for _, write := range []string{"legacyCarryMasked", "legacyObserve", "legacyObserve of a claimed record"} {
		t.Run(write, func(t *testing.T) {
			r := &replay{rig: newRig(t), emittedCount: map[int64]uint64{}, legacyPublished: map[int64]*legacyPublication{}}
			for _, run := range []struct {
				id    int64
				state modelRunState
			}{
				{1, modelRunState{Status: statusCompleted, Conclusion: conclusionFailure}},
				{2, modelRunState{Status: statusCompleted, Conclusion: "skipped"}},
			} {
				ctx, cancel := call()
				err := r.store.Record(ctx, observationOf(run.id, run.state, "1", false))
				cancel()
				if err != nil {
					t.Fatal(err)
				}
			}
			// The loop's first send writes the head's source key before it waits in the gate, so
			// only once it waits does the frozen write alone own the evidence frontier it checks.
			select {
			case <-r.gate.calls:
			case <-time.After(stepWait):
				t.Fatal("no revision send for the fixture's observations")
			}
			claimed := write == "legacyObserve of a claimed record"
			if claimed {
				r.virtual.advance(beforePass)
				if n, err := r.runPass(true); err != nil || n != 1 {
					t.Fatalf("the crashing pass published %d settlements (%v), want 1", n, err)
				}
			}
			before, _, _, err := r.rawState(1)
			if err != nil {
				t.Fatal(err)
			}
			want := cistore.ConcludedRun{CheckRunID: 1, Conclusion: conclusionFailure, URL: runURL(1), ObservedAt: completedAt(1).Format(time.RFC3339)}
			if before.Checks[checkName].Concluded != want || (before.Claim != nil) != claimed || before.SettledEmitted {
				t.Fatalf("the fixture is not an unsettled derived record keeping run 1's failure below its skipped run (claimed %t): %+v", claimed, before)
			}
			switch write {
			case "legacyCarryMasked":
				err = r.legacyCarryMasked(1)
			default:
				err = r.legacyObserve(1)
			}
			if err != nil {
				t.Fatal(err)
			}
			after, _, _, err := r.rawState(1)
			if err != nil {
				t.Fatal(err)
			}
			wantGeneration := before.Generation
			if claimed {
				wantGeneration++
			}
			if after.Generation != wantGeneration || (r.legacyPublished[1] != nil) != (write == "legacyObserve") {
				t.Fatalf("%s moved generation %d -> %d, want %d, and published %+v on main's channel", write, before.Generation, after.Generation, wantGeneration, r.legacyPublished[1])
			}
		})
	}
}
