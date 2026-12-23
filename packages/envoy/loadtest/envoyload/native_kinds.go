package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The kinds the driver's closed list names beside the sub-kinds of topology.FanoutPersistedKinds
// (README "The stored kinds").
const (
	kindCopy          = "copy"
	kindBurstCopy     = "burst copy"
	kindLateCopy      = "late copy"
	kindReceipt       = "receipt"
	kindPresence      = "presence"
	kindWake          = "wake"
	kindReadiness     = "readiness report"
	kindRecord        = "record"
	kindValidation    = "validation record"
	kindPassCopy      = "pass copy"
	kindNonceKey      = "nonce key"
	kindPurgeMarker   = "purge marker"
	kindRepairCopy    = "repair copy"
	kvOperationHeader = "KV-Operation"
	natsMsgSizeHeader = "Nats-Msg-Size"
)

// storedKindsReadBound bounds one step's read of every store, and storedKindsIdle how long a read
// waits for its next message before it asks its consumer whether any is still pending.
const (
	storedKindsReadBound = 5 * time.Minute
	storedKindsIdle      = 5 * time.Second
)

// storedKindsNoKindSubjects is how many subjects of no kind each store's read names.
const storedKindsNoKindSubjects = 20

// storedKindRow is one row of the closed list: the stream that holds it, its key in a bucket or
// its subject in a stream with each variable token in angle brackets, and its kinds, nil for a
// row of one kind.
type storedKindRow struct {
	store string
	form  string
	kinds []string
}

// storedKindRows is the closed list every stored message and key is matched against: each row of
// topology.FanoutPersistedKinds, its several kinds by name, with copies beside the session
// mailbox's markers, since that list has no row for a copy; the load's receipt and presence
// writes; and fan-out's wakes and readiness report.
func storedKindRows() []storedKindRow {
	var rows []storedKindRow
	for _, k := range topology.FanoutPersistedKinds() {
		row := storedKindRow{store: k.Store, form: k.Form}
		if k.Store == topology.FanoutStateBucket || k.Store == topology.FanoutLivenessBucket {
			row.store = "KV_" + k.Store
		}
		for kind := range k.Counts {
			// A repair copy is a stopped owner's pass record stored again, with a pass record's
			// headers, so it is one of the records and no read tells it apart.
			if kind != kindRepairCopy {
				row.kinds = append(row.kinds, kind)
			}
		}
		slices.Sort(row.kinds)
		if row.store == native.MailboxStream && row.form == native.SessionMailboxPrefix+"<sid>.<ctx>" {
			row.kinds = append(row.kinds, kindCopy, kindBurstCopy, kindLateCopy)
		}
		rows = append(rows, row)
	}
	return append(rows,
		storedKindRow{store: "KV_" + native.PositionsBucket, form: "n.<pkey>", kinds: []string{kindReceipt}},
		storedKindRow{store: "KV_" + native.PresenceBucket, form: "<sid>.<instance>", kinds: []string{kindPresence}},
		storedKindRow{store: bus.Stream, form: contracts.LegionWakeSubject("<token>"), kinds: []string{kindWake}},
		storedKindRow{store: bus.Stream, form: "private.<project>." + contracts.LegionWakeSubject("<token>"), kinds: []string{kindWake}},
		storedKindRow{store: "KV_" + topology.FanoutStateBucket, form: "readiness", kinds: []string{kindReadiness}},
	)
}

// storedKindStores are the stores the read covers, in the order the record lists them: each read
// whole, but ENVOY_NOTIFICATIONS, which holds the load's sources too, read through the subjects of
// fan-out's own rows alone (storedKindFilter).
var storedKindStores = []string{
	native.MailboxStream, "KV_" + topology.FanoutStateBucket, "KV_" + topology.FanoutLivenessBucket,
	"KV_" + native.PositionsBucket, "KV_" + native.PresenceBucket, topology.ControlStream, bus.Stream,
}

// storedKindFilter is the filter of stream's read: none for a stream read whole, and for
// ENVOY_NOTIFICATIONS each of its rows' forms with every variable token a wildcard, leaving out a
// form another one covers, since a consumer's filters may not overlap.
func storedKindFilter(stream string, rows []storedKindRow) []string {
	if stream != bus.Stream {
		return nil
	}
	var filters []string
	for _, row := range rows {
		if row.store != stream {
			continue
		}
		tokens := strings.Split(row.form, ".")
		for i, token := range tokens {
			if strings.HasPrefix(token, "<") && strings.HasSuffix(token, ">") {
				tokens[i] = "*"
			}
		}
		filters = append(filters, strings.Join(tokens, "."))
	}
	slices.Sort(filters)
	filters = slices.Compact(filters)
	return slices.DeleteFunc(slices.Clone(filters), func(f string) bool {
		return slices.ContainsFunc(filters, func(other string) bool { return other != f && subjectCovers(other, f) })
	})
}

// subjectCovers reports whether filter, whose * matches one token, matches every subject subject
// matches.
func subjectCovers(filter, subject string) bool {
	want, got := strings.Split(filter, "."), strings.Split(subject, ".")
	if len(want) != len(got) {
		return false
	}
	for i, token := range want {
		if token != "*" && token != got[i] {
			return false
		}
	}
	return true
}

// formMatches reports whether key, a bucket's key or a stream's subject, takes form: token by
// token, <partition> a partition's number and any other token in angle brackets one nonempty token.
func formMatches(form, key string) bool {
	want, got := strings.Split(form, "."), strings.Split(key, ".")
	if len(want) != len(got) {
		return false
	}
	for i, token := range want {
		switch {
		case token == "<partition>":
			if _, err := strconv.ParseUint(got[i], 10, 32); err != nil {
				return false
			}
		case strings.HasPrefix(token, "<") && strings.HasSuffix(token, ">"):
			if got[i] == "" {
				return false
			}
		case token != got[i]:
			return false
		}
	}
	return true
}

// KindTally is how many stored messages or keys of a kind a read found, their stored bytes, and the
// largest complete stored record among them: its body, headers, subject and the server's record
// overhead (storedSize).
type KindTally struct {
	Count   uint64 `json:"count"`
	Bytes   uint64 `json:"bytes"`
	Largest uint64 `json:"largest"`
}

// StoredSplit is a tally inside the full-store phase, of the messages stored at or after its
// start, and outside it, of those stored before.
type StoredSplit struct {
	Inside  KindTally `json:"inside"`
	Outside KindTally `json:"outside"`
}

// StoredKind is one kind of the closed list and its tally: its store, its form, and Kind, which of
// a row's several kinds it is, empty for a row of one kind.
type StoredKind struct {
	Store string `json:"store"`
	Form  string `json:"form"`
	Kind  string `json:"kind,omitempty"`
	StoredSplit
}

// StoredKindStore is one store's read: its filter, nil for a read of the whole stream, the last
// sequence the stream held when the read started, how many messages at or below it the read
// found, when it started and ended, the messages of no kind with up to
// storedKindsNoKindSubjects of their subjects, and the read's error, where it failed.
type StoredKindStore struct {
	Stream         string      `json:"stream"`
	Filter         []string    `json:"filter"`
	LastSeq        uint64      `json:"last_seq"`
	Read           uint64      `json:"read"`
	StartedAt      time.Time   `json:"started_at"`
	EndedAt        time.Time   `json:"ended_at"`
	NoKind         StoredSplit `json:"no_kind"`
	NoKindSubjects []string    `json:"no_kind_subjects"`
	Error          *string     `json:"error,omitempty"`
}

// StoredKinds is a native step's read of fan-out's stores, the load's receipt and presence writes
// and fan-out's own subjects on ENVOY_NOTIFICATIONS at its end (phases[].stored_kinds): when the
// run's full-store phase began, null before it, each store's read, and each kind of the closed
// list with its tally, a kind no message took among them.
type StoredKinds struct {
	FullStoreFrom *time.Time        `json:"full_store_from"`
	Stores        []StoredKindStore `json:"stores"`
	Kinds         []StoredKind      `json:"kinds"`
}

// storedSize is the bytes a stream takes for the message a headers-only delivery of subject with
// header shows: its stored headers, header without the Nats-Msg-Size line the delivery adds, and
// that line's value, its body's length (softlimit.StoredSize, after nats-server's
// fileStoreMsgSizeRaw).
func storedSize(subject string, header nats.Header) (uint64, error) {
	body, err := strconv.ParseUint(header.Get(natsMsgSizeHeader), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("a headers-only delivery of %s names no body size: %w", subject, err)
	}
	stored := maps.Clone(header)
	delete(stored, natsMsgSizeHeader)
	return softlimit.StoredSize(subject, stored, nil) + body, nil
}

// classifyStored is the kind of a message stored on subject in stream with header: the index of
// its row in rows and which of its kinds it is, ok false for a message of no kind. A copy is a
// message on the session mailbox's form with no marker header: a burst copy where burst holds its
// source's sequence, a late copy where it is otherwise stored inside the full-store phase.
func classifyStored(rows []storedKindRow, stream, subject string, header nats.Header, inside bool, burst map[uint64]bool) (int, string, bool) {
	key := subject
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		var cut bool
		if key, cut = strings.CutPrefix(subject, "$KV."+bucket+"."); !cut {
			return 0, "", false
		}
	}
	row := slices.IndexFunc(rows, func(r storedKindRow) bool { return r.store == stream && formMatches(r.form, key) })
	if row < 0 {
		return 0, "", false
	}
	r := rows[row]
	var kind string
	switch {
	case r.kinds == nil:
		return row, "", true
	case len(r.kinds) == 1:
		kind = r.kinds[0]
	case slices.Contains(r.kinds, kindCopy):
		switch marker := header.Get(native.HeaderMarker); {
		case marker == "":
			seq, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
			switch {
			case err != nil:
				return 0, "", false
			case burst[seq]:
				kind = kindBurstCopy
			case inside:
				kind = kindLateCopy
			default:
				kind = kindCopy
			}
		case marker == native.MarkerGap:
			kind = header.Get(native.HeaderGapKind)
		default:
			kind = marker
		}
	case slices.Contains(r.kinds, kindPurgeMarker):
		kind = kindNonceKey
		if header.Get(kvOperationHeader) != "" {
			kind = kindPurgeMarker
		}
	case slices.Contains(r.kinds, kindValidation):
		kind = kindRecord
		if slices.Contains(r.kinds, kindPassCopy) {
			kind = kindPassCopy
		}
		if _, ok := header[listenerwire.CatchupAuthorityValidationHeader]; ok {
			kind = kindValidation
		}
	}
	if !slices.Contains(r.kinds, kind) {
		return 0, "", false
	}
	return row, kind, true
}

// readStoredKinds reads each store of storedKindStores through conn, its owning account's
// operator connection, and tallies every message at or below the last sequence the store held
// when its read started by its kind of the closed list, inside the full-store phase where it was
// stored at or after from, outside where before or where from is nil. burst holds the sequences of
// the full-store burst's sources. A store whose read fails keeps its error and what it read before.
// It also answers the copy lag of the copies in ENVOY_MAILBOXES whose source sources holds, with
// the source's stored time: each copy's stored time less its source's, by the session whose
// mailbox holds the copy.
func readStoredKinds(ctx context.Context, conn func(stream string) *nats.Conn, from *time.Time, burst map[uint64]bool, sources map[uint64]time.Time) (StoredKinds, copyLags) {
	ctx, cancel := context.WithTimeout(ctx, storedKindsReadBound)
	defer cancel()
	rows := storedKindRows()
	read := StoredKinds{FullStoreFrom: from, Stores: []StoredKindStore{}, Kinds: []StoredKind{}}
	lags := copyLags{}
	type rowKind struct {
		row  int
		kind string
	}
	index := map[rowKind]int{}
	for i, row := range rows {
		kinds := row.kinds
		if kinds == nil {
			kinds = []string{""}
		}
		for _, kind := range kinds {
			index[rowKind{i, kind}] = len(read.Kinds)
			read.Kinds = append(read.Kinds, StoredKind{Store: row.store, Form: row.form, Kind: kind})
		}
	}
	for _, stream := range storedKindStores {
		store := StoredKindStore{Stream: stream, Filter: storedKindFilter(stream, rows), NoKindSubjects: []string{}, StartedAt: time.Now().UTC()}
		err := readStoredStore(ctx, conn(stream), &store, time.Time{}, func(subject string, header nats.Header, at time.Time) error {
			size, err := storedSize(subject, header)
			if err != nil {
				return err
			}
			inside := from != nil && !at.Before(*from)
			if stream == native.MailboxStream && header.Get(native.HeaderMarker) == "" {
				seq, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
				if source, ok := sources[seq]; err == nil && ok {
					session := mailboxSession(subject)
					lags[session] = append(lags[session], float64(at.Sub(source))/float64(time.Millisecond))
				}
			}
			split := &store.NoKind
			if row, kind, ok := classifyStored(rows, stream, subject, header, inside, burst); ok {
				split = &read.Kinds[index[rowKind{row, kind}]].StoredSplit
			} else if len(store.NoKindSubjects) < storedKindsNoKindSubjects && !slices.Contains(store.NoKindSubjects, subject) {
				store.NoKindSubjects = append(store.NoKindSubjects, subject)
			}
			tally := &split.Outside
			if inside {
				tally = &split.Inside
			}
			tally.Count++
			tally.Bytes += size
			tally.Largest = max(tally.Largest, size)
			return nil
		})
		store.EndedAt = time.Now().UTC()
		if err != nil {
			text := err.Error()
			store.Error = &text
		}
		read.Stores = append(read.Stores, store)
	}
	return read, lags
}

// readKinds is a native step's stored kinds, read once its measures are collected, so the read
// adds to none of them, and its copy lag over sources, the step's sources stored in its steady
// window with their stored times. fill is the step's fill_mailboxes event, nil where it made none:
// its step, begun at started, is the run's full-store phase, and its burst's sources are kept for
// the reads of the steps after it.
func (n *nativeWorkload) readKinds(ctx context.Context, fill *nativeFill, started time.Time, sources map[uint64]time.Time) (*StoredKinds, copyLags) {
	if fill != nil {
		if n.fullStoreFrom == nil {
			from := started
			n.fullStoreFrom = &from
		}
		if n.burst == nil {
			n.burst = map[uint64]bool{}
		}
		for seq := range fill.store.burst {
			n.burst[seq] = true
		}
	}
	read, lags := readStoredKinds(ctx, n.storeConnection, n.fullStoreFrom, n.burst, sources)
	return &read, lags
}

// copyLags is each copy's lag, its stored time less its source's, in milliseconds, by the session
// whose mailbox holds it.
type copyLags map[string][]float64

// summary is the lag of every copy, whichever session's.
func (c copyLags) summary() LatencySummary {
	var all []float64
	for _, lags := range c {
		all = append(all, lags...)
	}
	return latencySummary(all)
}

// HotRecipient is a window's hot recipient, delivery spec v63's "Hot recipient": the session the
// window's publication log offered the most copies, the lower session id where sessions tie; the
// copies a second it was offered; the lag of its copies of the window's sources; and the
// storage-to-receipt time of its deliveries to its healthy contexts, those not absent.
type HotRecipient struct {
	SessionID         string         `json:"session_id"`
	OfferedCopiesPerS float64        `json:"offered_copies_per_s"`
	CopyLag           LatencySummary `json:"copy_lag"`
	ReceiptLatency    LatencySummary `json:"receipt_latency"`
}

// readHotRecipient reads the hot recipient of a window secs seconds long from messages, the
// publication log's sources stored in it, whose recipients ledger gives; lags, the copy lag of
// their copies by session; and frames, the transcripts, absent's contexts left out as the step's
// count leaves them. It is nil where the window offered no session a copy, or has no length.
func readHotRecipient(messages []StoredMessage, ledger eligibility, secs float64, lags copyLags, frames []FrameTranscript, absent map[string]bool) *HotRecipient {
	if secs <= 0 {
		return nil
	}
	offered := map[string]int{}
	for _, m := range messages {
		for _, r := range ledger.EligibleRecipients(m).Recipients {
			if sid, ok := recipientSession(r); ok {
				offered[sid]++
			}
		}
	}
	hot, most := "", 0
	for sid, n := range offered {
		if n > most || n == most && sid < hot {
			hot, most = sid, n
		}
	}
	if most == 0 {
		return nil
	}
	receipts := DeliveryAccounting{}.CountStorageToReceipt(messages, sessionRecipients{ledger, hot}, frames, absent)
	return &HotRecipient{SessionID: hot, OfferedCopiesPerS: float64(most) / secs,
		CopyLag: latencySummary(slices.Clone(lags[hot])), ReceiptLatency: receipts.StorageToReceipt}
}

// recipientSession is the session of a session recipient, whose id is the session's, or on the
// native path its context's, <sid>/<ctx>, and whether r is one.
func recipientSession(r Recipient) (string, bool) {
	sid, _, _ := strings.Cut(r.ID, "/")
	return sid, r.Kind == RecipientSession
}

// sessionRecipients is ledger cut to one session: each message's eligible recipients that are that
// session's contexts.
type sessionRecipients struct {
	ledger  eligibility
	session string
}

func (s sessionRecipients) EligibleRecipients(m StoredMessage) EligibleResult {
	result := s.ledger.EligibleRecipients(m)
	result.Recipients = slices.DeleteFunc(slices.Clone(result.Recipients), func(r Recipient) bool {
		sid, ok := recipientSession(r)
		return !ok || sid != s.session
	})
	return result
}

// mailboxSession is the session whose mailbox subject is, "" for a mailbox of no session.
func mailboxSession(subject string) string {
	rest, ok := strings.CutPrefix(subject, native.SessionMailboxPrefix)
	if !ok {
		return ""
	}
	sid, _, _ := strings.Cut(rest, ".")
	return sid
}

// readStoredStore reads store.Stream through conn with a headers-only ordered consumer of
// store.Filter, from the first message stored at or after start, or from the stream's first where
// start is zero, handing visit each message's subject, headers and stored time, until it reaches a
// message at or past the last sequence the stream held when the read started, which it counts only
// at that sequence, or until its consumer has nothing pending, as a filtered read or a message an
// age removed can make first. It deletes the consumer when its read ends.
func readStoredStore(ctx context.Context, conn *nats.Conn, store *StoredKindStore, start time.Time, visit func(subject string, header nats.Header, at time.Time) error) error {
	if conn == nil {
		return fmt.Errorf("no connection to %s's owning account", store.Stream)
	}
	var info struct {
		State struct {
			LastSeq uint64 `json:"last_seq"`
		} `json:"state"`
	}
	if err := nativeAPI(ctx, conn, "$JS.API.STREAM.INFO."+store.Stream, nil, &info); err != nil {
		return err
	}
	store.LastSeq = info.State.LastSeq
	if store.LastSeq == 0 {
		return nil
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	config := jetstream.OrderedConsumerConfig{FilterSubjects: store.Filter, DeliverPolicy: jetstream.DeliverAllPolicy, HeadersOnly: true, InactiveThreshold: storedKindsReadBound}
	if !start.IsZero() {
		config.DeliverPolicy, config.OptStartTime = jetstream.DeliverByStartTimePolicy, &start
	}
	consumer, err := js.OrderedConsumer(ctx, store.Stream, config)
	if err != nil {
		return fmt.Errorf("read %s: %w", store.Stream, err)
	}
	messages, err := consumer.Messages()
	if err != nil {
		return fmt.Errorf("read %s: %w", store.Stream, err)
	}
	defer func() {
		messages.Stop()
		if info := consumer.CachedInfo(); info != nil {
			deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = js.DeleteConsumer(deleteCtx, store.Stream, info.Name)
			deleteCancel()
		}
	}()
	if info := consumer.CachedInfo(); info != nil && info.NumPending == 0 {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("read %s: %w", store.Stream, err)
		}
		msg, err := messages.Next(jetstream.NextMaxWait(storedKindsIdle))
		if errors.Is(err, nats.ErrTimeout) {
			pending, infoErr := consumer.Info(ctx)
			if infoErr != nil {
				return fmt.Errorf("read %s: %w", store.Stream, infoErr)
			}
			if pending.NumPending == 0 {
				return nil
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", store.Stream, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			return fmt.Errorf("read %s: %w", store.Stream, err)
		}
		if meta.Sequence.Stream > store.LastSeq {
			return nil
		}
		if err := visit(msg.Subject(), msg.Headers(), meta.Timestamp); err != nil {
			return err
		}
		store.Read++
		if meta.Sequence.Stream == store.LastSeq || meta.NumPending == 0 {
			return nil
		}
	}
}
