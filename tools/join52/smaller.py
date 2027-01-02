# smaller.py <docs dir> <out dir>: the refusals of one decision in one statement each, for the second part.
import sys,pathlib
I,O=map(pathlib.Path,sys.argv[1:])
def sub(s,*pairs):
    for a,b in pairs:
        assert s.count(a)==1,(s.count(a),a[:110]); s=s.replace(a,b)
    return s
p='guarded_refusals.go'; s=(I/p).read_text()
s=sub(s,
('''	var won []crdt.ID
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clock, why := max(from[client], heldClock(held, client)), withThem
		if _, listed := direct[client]; listed {
			why = cause
		}
		result, err := tx.Exec(ctx, `
			insert into doc_refused_clients as known (artifact_id, client, from_clock, cause)
			values ($1, $2, $3, $4)
			on conflict (artifact_id, client) do update set from_clock = excluded.from_clock
			where known.from_clock > excluded.from_clock
		`, room, int64(uint64(client)), int64(clock), why)
		if err != nil {
			return storedRefusal{}, fmt.Errorf("record the document's refused client: %w", err)
		}
		if result.RowsAffected() > 0 {
			won = append(won, crdt.ID{Client: client, Clock: clock})
		}
	}
''','''	refusing := make([]crdt.ID, 0, len(from))
	for client, clock := range from {
		refusing = append(refusing, crdt.ID{Client: client, Clock: max(clock, heldClock(held, client))})
	}
	won, err := recordRefused(ctx, tx, room, refusing, direct, cause, withThem)
	if err != nil {
		return storedRefusal{}, err
	}
'''),
('''			ranges[id.Client] = refusedSuffix(id.Clock)
			if _, err := tx.Exec(ctx, `
				delete from doc_guarded_ranges where artifact_id = $1 and client = $2 and clock >= $3
			`, room, int64(uint64(id.Client)), int64(id.Clock)); err != nil {
				return storedRefusal{}, fmt.Errorf("delete refused document markers: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				update doc_guarded_ranges set length = $3 - clock
				where artifact_id = $1 and client = $2 and clock < $3 and clock + length > $3
			`, room, int64(uint64(id.Client)), int64(id.Clock)); err != nil {
				return storedRefusal{}, fmt.Errorf("trim a refused document marker: %w", err)
			}
		}
''','''			ranges[id.Client] = refusedSuffix(id.Clock)
		}
		clients, clocks := clientsAndClocks(won)
		if _, err := tx.Exec(ctx, `
			delete from doc_guarded_ranges g using unnest($2::bigint[], $3::bigint[]) as refused(client, clock)
			where g.artifact_id = $1 and g.client = refused.client and g.clock >= refused.clock
		`, room, clients, clocks); err != nil {
			return storedRefusal{}, fmt.Errorf("delete refused document markers: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			update doc_guarded_ranges g set length = refused.clock - g.clock
			from unnest($2::bigint[], $3::bigint[]) as refused(client, clock)
			where g.artifact_id = $1 and g.client = refused.client and g.clock < refused.clock and g.clock + g.length > refused.clock
		`, room, clients, clocks); err != nil {
			return storedRefusal{}, fmt.Errorf("trim a refused document marker: %w", err)
		}
'''),
('''func storedRefusals(''','''func clientsAndClocks(ids []crdt.ID) (clients, clocks []int64) {
	for _, id := range ids {
		clients, clocks = append(clients, int64(uint64(id.Client))), append(clocks, int64(id.Clock))
	}
	return clients, clocks
}

func recordRefused(ctx context.Context, q store.Queryer, room string, refusing []crdt.ID, direct map[crdt.ClientID]uint64, cause, withThem string) (won []crdt.ID, err error) {
	clients, clocks := clientsAndClocks(refusing)
	listed := make([]bool, len(refusing))
	for index, id := range refusing {
		_, listed[index] = direct[id.Client]
	}
	rows, err := q.Query(ctx, `
		insert into doc_refused_clients as known (artifact_id, client, from_clock, cause)
		select $1, client, clock, case when listed then $5 else $6 end
		from unnest($2::bigint[], $3::bigint[], $4::boolean[]) as refused(client, clock, listed)
		on conflict (artifact_id, client) do update set from_clock = excluded.from_clock
		where known.from_clock > excluded.from_clock
		returning client, from_clock
	`, room, clients, clocks, listed, cause, withThem)
	if err != nil {
		return nil, fmt.Errorf("record the document's refused clients: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var client, clock int64
		if err := rows.Scan(&client, &clock); err != nil {
			return nil, fmt.Errorf("record the document's refused clients: %w", err)
		}
		won = append(won, crdt.ID{Client: crdt.ClientID(uint64(client)), Clock: uint64(clock)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("record the document's refused clients: %w", err)
	}
	slices.SortFunc(won, func(a, b crdt.ID) int { return cmp.Compare(a.Client, b.Client) })
	return won, nil
}

func storedRefusals('''))
(O/p).write_text(s)
# The list of every waiting part goes out with the last row alone, which is the row whose value the reader keeps.
p='room_catch_up.go'; s=(I/p).read_text()
s=sub(s,('''	       (select jsonb_agg(` + guardedMarkerSQL + `) from doc_guarded_ranges g where g.artifact_id = (select $1::uuid))` + catchUpRows + `
''','''	       case when lead(stored.version) over (order by stored.version) is null
	            then (select jsonb_agg(` + guardedMarkerSQL + `) from doc_guarded_ranges g where g.artifact_id = (select $1::uuid)) end` + catchUpRows + `
'''))
(O/p).write_text(s)
p='read_behind.go'; s=(I/p).read_text()
s=sub(s,('''	       (select jsonb_agg(` + guardedMarkerSQL + `) from doc_guarded_ranges g where g.artifact_id = (select $1::uuid))
	from bounds
''','''	       case when lead(wanted.version) over (order by wanted.version) is null
	            then (select jsonb_agg(` + guardedMarkerSQL + `) from doc_guarded_ranges g where g.artifact_id = (select $1::uuid)) end
	from bounds
'''))
(O/p).write_text(s)
# Case six: a page's message waits while the limit of waiting deletions is lifted for another process's row.
p='waiting_deletions.go'; s=(I/p).read_text()
s=sub(s,('''func (s *Service) applyPastDeletionLimit(live *crdt.Doc, update []byte, origin any) error {
''','''func (instance *roomInstance) withinDeletionLimit(apply func() error) error {
	if instance != nil {
		instance.deletionLimit.RLock()
		defer instance.deletionLimit.RUnlock()
	}
	return apply()
}

func (s *Service) applyPastDeletionLimit(live *crdt.Doc, update []byte, origin any) error {
	if instance := s.instanceOf(live); instance != nil {
		instance.deletionLimit.Lock()
		defer instance.deletionLimit.Unlock()
	}
'''))
(O/p).write_text(s)
p='roomcursor.go'; s=(I/p).read_text()
s=sub(s,('''	waitingRemovals *crdt.IDSet
}
''','''	waitingRemovals *crdt.IDSet
	deletionLimit   sync.RWMutex
}
'''))
(O/p).write_text(s)
p='websocket.go'; s=(I/p).read_text()
s=sub(s,('''	err := apply()
	panicked = false
''','''	err := instance.withinDeletionLimit(apply)
	panicked = false
'''))
(O/p).write_text(s)
p='waiting_deletions_test.go'; s=(I/p).read_text()
s=sub(s,('''func TestADocumentPastTheLimitOfWaitingDeletionsTakesWhatAddsNone(''','''func TestAPagesDeletionsKeepTheirLimitWhileAnotherProcessesRowIsRead(t *testing.T) {
	t.Parallel()
	const waits = 4
	s, room, _, _, _, _ := openGuardedPageRoom(t, false)
	live := s.srv.GetDoc(room)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, s.store)), room, unknownDeleteRanges(waits))
	update, answered := unknownDeleteRanges(maxWaitingDeletions+1), make(chan error, 1)
	testcleanup.Add(t, live.OnAfterTransaction(func(txn *crdt.Transaction) {
		if _, row := txn.Origin.(*remoteUpdateOrigin); !row {
			return
		}
		go func() {
			answered <- s.onPeerUpdate(websocket.PeerUpdateInfo{Room: room, Doc: live, Origin: "page", Update: update}, func() error {
				return crdt.ApplyUpdateV1(live, update, "page")
			})
		}()
		testwait.Span(t, 200*time.Millisecond, "the span lets the page's message in where nothing holds it until the row is read")
	}))
	if _, err := s.catchUpRoom(t.Context(), s.store.Pool, room, live); err != nil {
		t.Fatal(err)
	}
	_ = testwait.Receive(t, "the answer to the page's message", answered)
	requireWaitingDeletions(t, live, waits)
}

func TestADocumentPastTheLimitOfWaitingDeletionsTakesWhatAddsNone('''),
('''	"github.com/reearth/ygo/crdt"
''','''	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
'''),
('''	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
''','''	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
'''))
(O/p).write_text(s)
