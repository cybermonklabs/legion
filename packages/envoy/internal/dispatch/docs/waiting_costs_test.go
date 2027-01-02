//go:build testhooks

package docs

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachOfManyWaitingMessagesIsRefusedOnItsOwn(t *testing.T) {
	t.Parallel()
	const waiting = 200_000
	service, judge := &Service{}, &roomRendering{}
	service.refusals.Stop()
	for client := range crdt.ClientID(waiting) {
		judge.messages.add(&waitingMessage{ranges: []guardedRange{{client: client, clock: 5, length: 1}}, record: new(messageRecord)})
	}
	decided := make(chan []*waitingMessage, 1)
	go func() {
		for client := crdt.ClientID(0); client < waiting; client += 2 {
			items := []crdt.ID{{Client: client, Clock: 5}}
			<-service.refuseMessages("", judge, judge.refusedBy(items, nil), refusalDecision{items: items, alone: true})
		}
		decided <- judge.messages.waiting
	}()
	left := testwait.Receive(t, "the messages that no refusal names", decided)
	if len(left) != waiting/2 || slices.ContainsFunc(left, func(message *waitingMessage) bool { return message.ranges[0].client%2 == 0 }) {
		t.Fatalf("%d messages wait, want the %d that no refusal names", len(left), waiting/2)
	}
}

func TestARefusalFindsEachWaitingMessageThatFallsWithIt(t *testing.T) {
	t.Parallel()
	type edit struct {
		message *waitingMessage
		ranges  []guardedRange
	}
	for seed := range uint64(300) {
		random, judge := rand.New(rand.NewPCG(seed, 0)), &roomRendering{}
		var edits []edit
		for range 40 {
			if random.IntN(3) > 0 {
				var ranges []guardedRange
				for range 1 + random.IntN(3) {
					ranges = append(ranges, guardedRange{client: crdt.ClientID(random.IntN(6)), clock: uint64(random.IntN(30)), length: 1 + uint64(random.IntN(4))})
				}
				ranges = guardedRangesOf(idsForRanges(ranges))
				message := &waitingMessage{ranges: ranges, record: new(messageRecord)}
				judge.messages.add(message)
				edits = append(edits, edit{message, ranges})
				continue
			}
			items := []crdt.ID{{Client: crdt.ClientID(random.IntN(6)), Clock: uint64(random.IntN(30))}}
			var all [][]guardedRange
			for _, edit := range edits {
				all = append(all, edit.ranges)
			}
			want := make(map[*waitingMessage]struct{})
			for _, index := range fallenWith(refusedClocks(items), all, func(index int) bool { return holdsAny(items, all[index]) }) {
				want[edits[index].message] = struct{}{}
			}
			fallen := judge.refusedBy(items, nil)
			if len(fallen) != len(want) || slices.ContainsFunc(fallen, func(message *waitingMessage) bool { _, falls := want[message]; return !falls }) {
				t.Fatalf("seed %d: %d messages fall with the refusal of %v, want %d", seed, len(fallen), items, len(want))
			}
			for _, message := range fallen {
				items = append(items, firstClocks(message.ranges)...)
			}
			judge.dropRefused(items)
			for index := range edits {
				edits[index].ranges = rangesBefore(refusedClocks(items), edits[index].ranges)
			}
			edits = slices.DeleteFunc(edits, func(edit edit) bool { return len(edit.ranges) == 0 })
			if !slices.EqualFunc(judge.messages.waiting, edits, func(message *waitingMessage, edit edit) bool {
				return message == edit.message && slices.Equal(message.ranges, edit.ranges)
			}) {
				t.Fatalf("seed %d: %d messages wait after the refusal of %v, want %d, or their parts differ", seed, len(judge.messages.waiting), items, len(edits))
			}
		}
	}
}

func storeWaitingMessages(t *testing.T, p *PgVersioned, room string, n int) []waitingMessage {
	t.Helper()
	versions, updates, clients := make([]int64, n), make([][]byte, n), make([]int64, n)
	messages := make([]waitingMessage, n)
	for at := range n {
		client := uint64(20_000 + at)
		versions[at], clients[at] = int64(at+10), int64(client)
		updates[at] = craftedItemAfter(client, 0, crdt.ID{Client: 5}, stringContent, func(e *encoding.Encoder) { e.WriteVarString("x") })
		messages[at] = waitingMessage{version: versions[at], ranges: []guardedRange{{client: crdt.ClientID(client), length: 1}}, size: &messageSize{visible: 1}}
		messages[at].record = storedRecord(messages[at])
	}
	if _, err := p.pool().Exec(context.Background(), `
		with edits as (select * from unnest($2::bigint[], $3::bytea[], $4::bigint[]) as edit(version, update, client)),
		stored as (insert into doc_updates (artifact_id, version, update, content_changed) select $1::uuid, version, update, false from edits)
		insert into doc_guarded_ranges (artifact_id, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, repeated_bytes)
		select $1::uuid, version, client, 0, 1, 0, 1, 0, 0 from edits
	`, room, versions, updates, clients); err != nil {
		t.Fatal(err)
	}
	return messages
}

func TestARefusalIsStoredBesideManyWaitingMessages(t *testing.T) {
	t.Parallel()
	_, p, room, _ := storeWaitingBase(t)
	refused := storeWaitingMessages(t, p, room, 4_000)[0].ranges[0].client
	stored, err := p.refuseDecided(context.Background(), room, refusalDecision{items: []crdt.ID{{Client: refused}}, cause: &textLimitRefusal{}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []crdt.ID{{Client: refused}}; !slices.Equal(stored.won, want) {
		t.Fatalf("the refusal of %v is stored, want that of %v", stored.won, want)
	}
}

func TestEachOfManyStoredRowsIsReadOnItsOwn(t *testing.T) {
	t.Parallel()
	const rows = 100_000
	update := craftedItemAfter(7, 0, crdt.ID{Client: 5}, stringContent, func(e *encoding.Encoder) { e.WriteVarString("x") })
	var cuts guardedCuts
	for row := range int64(rows) {
		clock, length := int64(0), int64(1)
		if err := cuts.add(row, storedMarker{client: &row, clock: &clock, length: &length, version: &row}); err != nil {
			t.Fatal(err)
		}
	}
	read := make(chan error, 1)
	go func() {
		for row := range int64(rows) {
			if _, _, err := cuts.split(row, update); err != nil {
				read <- err
				return
			}
		}
		read <- nil
	}()
	if err := testwait.Receive(t, "the end of the rows", read); err != nil {
		t.Fatal(err)
	}
}

func TestEachStoredMessageLandsAtTheSameCostBesideManyOthers(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts what the whole process allocates (runtime.MemStats),
	const few, many = 100, 1_000
	perMessage := func(n int) float64 {
		_, p, room, _ := storeWaitingBase(t)
		var landed []guardedRange
		var partial []waitingMessage
		for _, stored := range storeWaitingMessages(t, p, room, n) {
			whole := stored
			whole.before, whole.ranges = &stored, nil
			landed, partial = append(landed, stored.ranges...), append(partial, whole)
		}
		return testing.AllocsPerRun(1, func() {
			statements, err := landedGuardRewrites(context.Background(), p.pool(), room, math.MaxInt64, landed, partial, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != n+1 {
				t.Fatalf("%d messages land in %d statements, want one for each row and one for the markers", n, len(statements))
			}
		}) / float64(n)
	}
	if ofFew, ofMany := perMessage(few), perMessage(many); ofMany > 1.5*ofFew {
		t.Fatalf("the landing of each of %d stored messages allocated %.0f times, and of each of %d %.0f times", few, ofFew, many, ofMany)
	}
}

func TestABatchIsCutAtTheSameCostBesideManyRefusedClients(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts what the whole process allocates (runtime.MemStats),
	const batch, few, many = 256, 10, 10_000
	cost := func(refused int) float64 {
		from := map[crdt.ClientID]uint64{0: 0}
		for client := range refused {
			from[crdt.ClientID(1_000_000+client)] = 0
		}
		return testing.AllocsPerRun(1, func() {
			updates := make([]BrowserUpdate, batch)
			for client := range updates {
				ranges := []guardedRange{{client: crdt.ClientID(client), length: 1}}
				updates[client] = BrowserUpdate{
					Update:   craftedItemAfter(uint64(client), 0, crdt.ID{Client: 999}, stringContent, func(e *encoding.Encoder) { e.WriteVarString("x") }),
					guarded:  ranges,
					message:  arrivedMessage(ranges, nil, &messageSize{}).record,
					instance: &roomInstance{},
				}
			}
			kept, err := cutRefusedFrom(from, updates)
			if err != nil {
				t.Fatal(err)
			}
			for client, update := range kept {
				if stands := len(update.guarded) == 1; len(kept) != batch || stands != (client != 0) {
					t.Fatalf("update %d of %d has %d waiting parts beside the refusal of client 0", client, len(kept), len(update.guarded))
				}
			}
		})
	}
	if besideFew, besideMany := cost(few), cost(many); besideMany > 1.5*besideFew {
		t.Fatalf("a batch of %d updates allocated %.0f times beside %d refused clients, and %.0f times beside %d", batch, besideFew, few, besideMany, many)
	}
}
