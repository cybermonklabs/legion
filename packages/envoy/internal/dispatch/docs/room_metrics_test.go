package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newMeteredService(t *testing.T, database *store.Store, registry *metrics.Registry, with ...func(*Deps)) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Settle, deps.Metrics = time.Hour, registry
	deps.RoomIdleTimeout = heldRoomIdleTimeout
	for _, change := range with {
		change(&deps)
	}
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service
}

func sampleOf(t *testing.T, registry *metrics.Registry, family, name, labels string) float64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(family)), "\n") {
		value, found := strings.CutPrefix(line, name+labels+" ")
		if !found {
			continue
		}
		read, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("the value of %q: %v", line, err)
		}
		return read
	}
	return 0
}

func gauge(t *testing.T, registry *metrics.Registry, name string) int64 {
	t.Helper()
	return int64(sampleOf(t, registry, name, name, ""))
}

// The room gauges follow what the service holds: two rooms, each with a writable document socket,
// and a third socket on the first, whose page creates what no live process reads, so its token is
// answered read-only, read 2 rooms, 3 document sockets (DocumentSockets, which the API serves as
// envoy_dispatch_sockets{kind="document"}) and 2 editors; a re-check that revokes one writable
// socket takes it out of the editors at once, and out of the sockets once it has closed; closing
// the read-only one takes it out too. A writable socket that its issue's close or its page ended is
// no editor while the service still holds it. A socket held in admission past the connection cap's place
// and a second one the cap refuses with 503 before any upgrade move no socket count, and add no
// editor. A socket refused as outside the schema is upgraded only to be closed, and counts while it
// waits for its page's close reply, and not once it has closed.
func TestRoomGaugesCountRoomsSocketsAndEditors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first := createIssueDocument(t, database, 1, "# First")
	second := createIssueDocument(t, database, 2, "# Second")
	registry := metrics.New()
	service := newMeteredService(t, database, registry)
	server := newTestServer(t, service)
	seedServiceText(t, service, first, "First.\n")
	seedServiceText(t, service, second, "Second.\n")
	state := func() (rooms, sockets, editors int64) {
		return gauge(t, registry, roomsGauge), service.DocumentSockets(), gauge(t, registry, documentEditorsGauge)
	}
	await := func(what string, rooms, sockets, editors int64) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			gotRooms, gotSockets, gotEditors := state()
			return fmt.Sprintf("rooms %d, document sockets %d, editors %d", gotRooms, gotSockets, gotEditors),
				gotRooms == rooms && gotSockets == sockets && gotEditors == editors
		})
	}
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	current, newer := page(version, creatable), page(version+1, creatable)
	revoked := mustDialPage(t, server.URL, first, current)
	if !tokenWritable(t, revoked, first, current.Get("schema_version")) {
		t.Fatal("a current page was authenticated read-only")
	}
	kept := mustDialPage(t, server.URL, second, newer)
	if !tokenWritable(t, kept, second, newer.Get("schema_version")) {
		t.Fatal("a page one version newer creating what this process creates was authenticated read-only")
	}
	await("two rooms with one writable socket each", 2, 2, 2)
	unreadable := page(version+1, version+1)
	readOnly := mustDialPage(t, server.URL, first, unreadable)
	if tokenWritable(t, readOnly, first, unreadable.Get("schema_version")) {
		t.Fatal("a page creating what no live process reads was authenticated read-write")
	}
	if rooms, sockets, editors := state(); rooms != 2 || sockets != 3 || editors != 2 {
		t.Fatalf("beside a socket answered read-only the gauges read %d rooms, %d document sockets and %d editors, want 2, 3 and 2: the read-only socket counts as a socket and not as an editor", rooms, sockets, editors)
	}

	service.schemaAdmissions.revokeUnless(schemaFleet{minVersion: version, maxCreatable: version + 1})
	if _, sockets, editors := state(); editors != 1 || sockets != 3 {
		t.Fatalf("once the re-check revoked one writable socket the gauges read %d editors and %d sockets, want 1 editor and the socket still counted until it closes", editors, sockets)
	}
	requireRevokedClose(t, revoked, "the revoked socket")
	await("the revoked socket to leave the count once it closed", 2, 2, 1)
	_ = readOnly.Close()
	testwait.Until(t, "the closed read-only socket to leave the count", func() (string, bool) {
		sockets := service.DocumentSockets()
		return fmt.Sprintf("document sockets %d", sockets), sockets == 1
	})

	t.Run("a socket ended by its issue's close or by its page is no editor while it is still held", func(t *testing.T) {
		registry := metrics.New()
		holding := newMeteredService(t, database, registry)
		closed, closeSocket := context.WithCancelCause(context.Background())
		left, leave := context.WithCancel(context.Background())
		for _, end := range []*socketEnd{newSocketEnd(closed, context.Background()), newSocketEnd(context.Background(), left)} {
			admission := &schemaAdmission{end: end}
			holding.schemaAdmissions.admit(admission)
			holding.schemaAdmissions.answered(admission, true)
		}
		if editors := gauge(t, registry, documentEditorsGauge); editors != 2 {
			t.Fatalf("two writable sockets read as %d editors, want 2", editors)
		}
		closeSocket(storeHoldClose{cause: errIssueAdmissionRevoked})
		if editors := gauge(t, registry, documentEditorsGauge); editors != 1 {
			t.Fatalf("once an issue's close ended one of two writable sockets the gauge reads %d editors, want 1", editors)
		}
		leave()
		if editors := gauge(t, registry, documentEditorsGauge); editors != 0 {
			t.Fatalf("once the page of the other left the gauge reads %d editors, want 0", editors)
		}
	})

	t.Run("a socket refused for capacity before its upgrade counts nowhere", func(t *testing.T) {
		registry := metrics.New()
		held, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		capped := newMeteredService(t, database, registry, func(deps *Deps) { deps.MaxDocConnections = 1 })
		capped.afterSocketIssueRead = func(string) {
			once.Do(func() {
				close(held)
				<-release
			})
		}
		cappedServer := newTestServer(t, capped)
		admitted := dialSocketAsync(t, cappedServer.URL, first)
		testwait.Receive(t, "the first socket to hold in its admission, its connection's place taken", held)
		if sockets, editors := capped.DocumentSockets(), gauge(t, registry, documentEditorsGauge); sockets != 0 || editors != 0 {
			t.Fatalf("while a socket holds in admission the gauges read %d sockets and %d editors, want none", sockets, editors)
		}
		refuseSocket(t, cappedServer.URL, first, "a socket past the connection cap")
		if sockets, editors := capped.DocumentSockets(), gauge(t, registry, documentEditorsGauge); sockets != 0 || editors != 0 {
			t.Fatalf("after the cap refused a socket the gauges read %d sockets and %d editors, want none", sockets, editors)
		}
		close(release)
		opened := testwait.Receive(t, "the held socket to open once released", admitted)
		if opened.err != nil {
			t.Fatalf("the held socket: %v", opened.err)
		}
		_ = opened.connection.Close()
	})

	t.Run("a socket refused outside the schema counts until its close reply", func(t *testing.T) {
		outside := createIssueDocument(t, database, 3, "# Outside")
		seedServiceText(t, service, outside, "before")
		if err := AppendRenderOnlySchemaViolationForTest(context.Background(), service.store, outside); err != nil {
			t.Fatal(err)
		}
		refusing := newMeteredService(t, database, metrics.New())
		refusing.srv.CloseFrameTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
		refusingServer := newTestServer(t, refusing)
		connection, response, err := dialPage(t, refusingServer.URL, outside, current)
		if err != nil {
			t.Fatalf("connect outside-schema document: response=%#v err=%v, want an upgrade the server closes", response, err)
		}
		defer connection.Close()
		connection.SetCloseHandler(func(int, string) error { return nil })
		_ = connection.SetReadDeadline(socketDeadline(t))
		var closed *gws.CloseError
		if _, _, err := connection.ReadMessage(); !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
			t.Fatalf("the refused socket ended with %v, want its close %d", err, documentSchemaCloseCode)
		}
		if sockets := refusing.DocumentSockets(); sockets != 1 {
			t.Fatalf("while the refused socket waits for its page's close reply the service counts %d document sockets, want 1", sockets)
		}
		_ = connection.Close()
		testwait.Until(t, "the refused socket to leave the count once it closed", func() (string, bool) {
			sockets := refusing.DocumentSockets()
			return fmt.Sprintf("document sockets %d", sockets), sockets == 0
		})
	})
}

// The largest room append queue is the most updates one room's persistence has yet to take: two
// rooms whose first append each waits on its document's lock, and behind it 3 and 7 browser updates
// not taken, read 7, where the queues together hold 10; once the locks go, every queue drains and
// the gauge reads 0. The resident bytes gauge reads the encoded bytes RoomFigures reads.
func TestRoomResidentBytesAndLargestQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registry := metrics.New()
	service := newMeteredService(t, database, registry)
	rooms := []string{createIssueDocument(t, database, 1, "# First"), createIssueDocument(t, database, 2, "# Second")}
	var unlocks []func()
	for index, room := range rooms {
		seedServiceText(t, service, room, "Seeded.\n")
		if err := service.warmLiveDocument(context.Background(), room); err != nil {
			t.Fatalf("load room %s: %v", room, err)
		}
		waitForLandedAppends(t, service, room)
		unlocks = append(unlocks, holdDocumentLock(t, database, room))
		for edit := range []int{4, 8}[index] {
			editAsPeer(t, service, room, appendBlocks(t, fmt.Sprintf("Edit %d.\n", edit)))
		}
	}
	testwait.Until(t, "both rooms' first appends to wait on their document's lock", func() (string, bool) {
		waiting := waitingAdvisoryLocks(t, database)
		return fmt.Sprintf("%d appends wait", waiting), waiting >= 2
	})
	figures := service.RoomFigures()
	if figures.PendingUpdates != 10 {
		t.Fatalf("the rooms hold %d updates their persistence has not taken, want 3 and 7, 10 in all", figures.PendingUpdates)
	}
	if largest := gauge(t, registry, roomAppendQueueMaxGauge); largest != 7 {
		t.Errorf("the largest append queue reads %d, want 7", largest)
	}
	if resident := gauge(t, registry, roomResidentBytesGauge); resident <= 0 || resident != service.RoomFigures().ResidentBytes {
		t.Errorf("the resident bytes gauge reads %d, want the %d bytes RoomFigures reads, above 0", resident, service.RoomFigures().ResidentBytes)
	}
	for _, unlock := range unlocks {
		unlock()
	}
	testwait.Until(t, "every room's queue to drain once the locks went", func() (string, bool) {
		largest := gauge(t, registry, roomAppendQueueMaxGauge)
		return fmt.Sprintf("the largest queue reads %d", largest), largest == 0
	})
}

func roomSyncSends(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	prefix := roomSyncSendsCounter + `{channel="`
	for line := range strings.SplitSeq(string(registry.Text(roomSyncSendsCounter)), "\n") {
		labels, found := strings.CutPrefix(line, prefix)
		if !found {
			continue
		}
		channel, value, _ := strings.Cut(labels, `"} `)
		read, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the value of %q: %v", line, err)
		}
		counts[channel] = read
	}
	return counts
}

func roomSyncRise(t *testing.T, registry *metrics.Registry, act func()) map[string]int64 {
	t.Helper()
	before := roomSyncSends(t, registry)
	act()
	rose := map[string]int64{}
	for channel, count := range roomSyncSends(t, registry) {
		if count != before[channel] {
			rose[channel] = count - before[channel]
		}
	}
	return rose
}

// Every channel a room sends to the other processes counts each notification at its send, one row
// for each channel of room sync's handlers, each driven by its own send path: a room's own append
// sends its head and its bare twin at its commit, and so does a joined write's append at the
// ledger's commit, and the stamp of the block-id backfill and of a settlement at the commit of its
// own transaction; a removal
// sends its channel at the joined transaction's commit, and on a transaction no ledger knows, as
// api's removal and a pre-mortem's retirement make it, once its writer counts what the
// announcement handed it after the commit; the awareness relay, a room query and its answer each
// send through the NOTIFY sender. A joined append that rolls back adds nothing, and neither does a
// removal that rolls back. dispatch_issue_open_changed is a channel rooms listen on and never send
// (a trigger sends it): closing an issue moves no channel. A channel added to the handlers without
// a row here fails the test.
func TestRoomSyncSendsCountEachChannel(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	registryA, registryB := metrics.New(), metrics.New()
	taskA := newMeteredService(t, database, registryA)
	taskB := newMeteredService(t, storetest.SecondProcess(t, database), registryB)
	wantInitial := map[string]int64{
		documentHeadChannel: 0, documentChangedChannel: 0, documentAwarenessChannel: 0,
		documentRemovedChannel: 0, documentQueryChannel: 0, documentAnswerChannel: 0,
	}
	for _, registry := range []*metrics.Registry{registryA, registryB} {
		if initial := roomSyncSends(t, registry); !maps.Equal(initial, wantInitial) {
			t.Fatalf("the initial room-sync scrape is %v, want each sending channel at zero: %v", initial, wantInitial)
		}
	}
	taskA.roomQueries.wait, taskB.roomQueries.wait = roomWait(t), roomWait(t)
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	runRoomSync(t, newRoomSync(taskA))
	runRoomSync(t, newRoomSync(taskB))
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	waitForLandedAppends(t, taskA, artifactID)
	waitForLandedAppends(t, taskB, artifactID)

	pair := map[string]int64{documentHeadChannel: 1, documentChangedChannel: 1}
	announced := func(rose map[string]int64) map[string]int64 {
		kept := maps.Clone(rose)
		maps.DeleteFunc(kept, func(channel string, _ int64) bool {
			return channel != documentHeadChannel && channel != documentChangedChannel
		})
		return kept
	}
	rows := map[string]func(t *testing.T){
		documentHeadChannel + " and " + documentChangedChannel: func(t *testing.T) {
			rose := roomSyncRise(t, registryB, func() {
				editAsPeer(t, taskB, artifactID, appendBlocks(t, "A browser's paragraph.\n"))
				waitForLandedAppends(t, taskB, artifactID)
			})
			if !maps.Equal(rose, pair) {
				t.Errorf("a room's own append raised %v, want %v", rose, pair)
			}
			rose = roomSyncRise(t, registryA, func() {
				if _, err := joinedApplyOps(taskA, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "A joined write's paragraph."}},
					model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
					t.Fatalf("a joined write: %v", err)
				}
			})
			if got := announced(rose); !maps.Equal(got, pair) {
				t.Errorf("a joined write's append raised %v at its commit, want %v", got, pair)
			}
			rose = roomSyncRise(t, registryA, func() {
				refused := errors.New("the write rolls back")
				if err := joinedWrite(taskA, func(ctx context.Context) error {
					if _, err := taskA.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Rolled back."}},
						model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
						return err
					}
					return refused
				}); !errors.Is(err, refused) {
					t.Fatalf("the write that rolls back answered %v, want its own refusal", err)
				}
			})
			if got := announced(rose); len(got) != 0 {
				t.Errorf("an append that rolled back raised %v, want no announcement", got)
			}
			unidentified := createIssueDocument(t, database, 3, "Unidentified.")
			seedUnidentifiedProofDocument(t, database, unidentified, "Unidentified.")
			rose = roomSyncRise(t, registryA, func() {
				if report := taskA.backfillBlockIDs(context.Background(), unidentified); report.Err != nil || report.Stamped == 0 {
					t.Fatalf("backfill the unidentified document's block ids = %+v, want a stamp", report)
				}
			})
			if got := announced(rose); !maps.Equal(got, pair) {
				t.Errorf("the block-id backfill's stamp raised %v at its commit, want %v", got, pair)
			}
			settled := createIssueDocument(t, database, 4, "Unidentified too.")
			seedUnidentifiedProofDocument(t, database, settled, "Unidentified too.")
			rose = roomSyncRise(t, registryA, func() { settleCurrentGeneration(t, taskA, settled) })
			if got := announced(rose); !maps.Equal(got, pair) {
				t.Errorf("a settlement's stamp raised %v at its commit, want %v", got, pair)
			}
		},
		documentRemovedChannel: func(t *testing.T) {
			removed := createIssueDocument(t, database, 2, "# Removed")
			removal := map[string]int64{documentRemovedChannel: 1}
			rose := roomSyncRise(t, registryA, func() {
				var sent RoomSignals
				if err := joinedWrite(taskA, func(ctx context.Context) error {
					var err error
					sent, err = AnnounceDocumentRemoved(ctx, ledgerFrom(ctx).tx, removed)
					return err
				}); err != nil {
					t.Fatalf("a joined removal: %v", err)
				}
				taskA.PublishRoomSignals(sent)
			})
			if !maps.Equal(rose, removal) {
				t.Errorf("a joined removal raised %v at its commit, want %v", rose, removal)
			}
			ctx := context.Background()
			for _, commits := range []bool{true, false} {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin a removal no ledger knows: %v", err)
				}
				testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
				var sent RoomSignals
				rose := roomSyncRise(t, registryA, func() {
					if sent, err = AnnounceDocumentRemoved(ctx, tx, removed); err != nil {
						t.Fatalf("a removal no ledger knows: %v", err)
					}
				})
				if len(rose) != 0 {
					t.Errorf("the announcement of a removal no ledger knows raised %v before its transaction ended, want nothing", rose)
				}
				rose = roomSyncRise(t, registryA, func() {
					if !commits {
						if err := tx.Rollback(ctx); err != nil {
							t.Fatalf("roll the removal back: %v", err)
						}
						return
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the removal: %v", err)
					}
					taskA.PublishRoomSignals(sent)
				})
				want := map[string]int64{}
				if commits {
					want = removal
				}
				if !maps.Equal(rose, want) {
					t.Errorf("a removal no ledger knows (committed %t) raised %v once its transaction ended, want %v", commits, rose, want)
				}
			}
		},
		documentAwarenessChannel: func(t *testing.T) {
			rose := roomSyncRise(t, registryA, func() {
				if err := taskA.notifyAwareness(context.Background(), artifactID, "{}"); err != nil {
					t.Fatalf("send an awareness notification: %v", err)
				}
			})
			if want := map[string]int64{documentAwarenessChannel: 1}; !maps.Equal(rose, want) {
				t.Errorf("an awareness send raised %v, want %v", rose, want)
			}
		},
		documentQueryChannel + " and " + documentAnswerChannel: func(t *testing.T) {
			beforeB := roomSyncSends(t, registryB)
			rose := roomSyncRise(t, registryA, func() {
				answers := askLegacyRoom(t, processPair{database: database, artifactID: artifactID, taskA: taskA, taskB: taskB}, roomQueryFlush)
				if len(answers) != 1 {
					t.Fatalf("the legacy flush answers = %+v, want task B's one answer", answers)
				}
			})
			if len(rose) != 0 {
				t.Errorf("answering an older build's query raised A's sends %v, want none", rose)
			}
			testwait.Until(t, "task B's answer to raise its "+documentAnswerChannel+" count", func() (int64, bool) {
				answered := roomSyncSends(t, registryB)[documentAnswerChannel] - beforeB[documentAnswerChannel]
				return answered, answered >= 1
			})
		},
		issueOpenChangedChannel: func(t *testing.T) {
			before := []map[string]int64{roomSyncSends(t, registryA), roomSyncSends(t, registryB)}
			if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
				t.Fatalf("close the document's issue: %v", err)
			}
			heard := func(service *Service) bool {
				state := service.lockExistingState(artifactID)
				if state == nil {
					return true
				}
				defer service.unlockState(artifactID, state)
				return state.closed
			}
			testwait.Until(t, "the rooms to hear the close", func() (string, bool) {
				closed := heard(taskA) && heard(taskB)
				return fmt.Sprintf("both rooms closed: %t", closed), closed
			})
			if after := []map[string]int64{roomSyncSends(t, registryA), roomSyncSends(t, registryB)}; !maps.Equal(after[0], before[0]) || !maps.Equal(after[1], before[1]) {
				t.Errorf("closing the issue moved the room-sync sends from %v to %v, want no channel moved", before, after)
			}
		},
	}
	handled := []string{documentAnswerChannel}
	for _, handler := range newRoomSync(taskA).handlers() {
		for _, channel := range handler.channels {
			handled = append(handled, channel.name)
		}
	}
	var covered []string
	for row := range rows {
		covered = append(covered, strings.Split(row, " and ")...)
	}
	if slices.Sort(handled); !slices.Equal(handled, slices.Sorted(slices.Values(covered))) {
		t.Fatalf("room sync handles the channels %q and the rows cover %q: each channel needs its row", handled, slices.Sorted(slices.Values(covered)))
	}
	for _, name := range []string{
		documentHeadChannel + " and " + documentChangedChannel, documentRemovedChannel, documentAwarenessChannel,
		documentQueryChannel + " and " + documentAnswerChannel, issueOpenChangedChannel,
	} {
		t.Run(name, rows[name])
	}
}

// A prune, a rebuild, a history delete and a retirement count their notifications once the
// transaction that announces them has committed: a prune in each of its two transactions, the others
// in one. Where Postgres refuses the commit it delivers no notification, and none is counted. The
// refusal passes over a write of the row's owner alone, since a prune takes its document in a commit
// of its own before it announces anything.
func TestRoomSyncSendsCountAReplacedHistoryOnceItCommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	registry := metrics.New()
	stored := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database)}
	service := newMeteredService(t, database, registry, func(deps *Deps) { deps.Persistence = stored })
	const refusal, none, first, second = "the test refuses this commit", "none", "the first", "the second"
	announced := map[string]int64{documentHeadChannel: 1, documentChangedChannel: 1}
	type outcome struct {
		refused string
		want    map[string]int64
	}
	for _, statement := range []string{
		`create table refused_commits (artifact_id uuid primary key, step text not null)`,
		`create function refuse_the_commit() returns trigger language plpgsql as $$
			begin
				if exists (select 1 from refused_commits
					where artifact_id = coalesce(new.artifact_id, old.artifact_id) and step = tg_argv[0]) then
					raise exception '` + refusal + `';
				end if;
				return new;
			end $$`,
		`create constraint trigger refuse_the_commit after insert or update of generation, head on doc_room_state
			deferrable initially deferred for each row execute function refuse_the_commit('` + first + `')`,
		`create constraint trigger refuse_the_commit after insert on artifact_retirements
			deferrable initially deferred for each row execute function refuse_the_commit('` + first + `')`,
		`create constraint trigger refuse_the_commit after delete on doc_checkpoints
			deferrable initially deferred for each row execute function refuse_the_commit('` + second + `')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the trigger that refuses a commit: %v", err)
		}
	}

	alice := model.Actor{Kind: "user", ID: "alice"}
	number := 0
	for _, sender := range []struct {
		name     string
		send     func(artifactID string) error
		outcomes []outcome
	}{
		{"prune", func(artifactID string) error {
			return service.persistence.PruneAfter(ctx, artifactID, 1, nil)
		}, []outcome{{none, map[string]int64{documentHeadChannel: 2, documentChangedChannel: 2}}, {first, nil}, {second, announced}}},
		{"rebuild", func(artifactID string) error {
			stored.invalid = true
			replacement := "Rebuilt.\n"
			return joinedWrite(service, func(ctx context.Context) error {
				_, _, err := service.RebuildDocument(ctx, artifactID, &replacement, alice, nil)
				return err
			})
		}, []outcome{{none, announced}, {first, nil}}},
		{"history delete", func(artifactID string) error {
			return service.persistence.Delete(ctx, artifactID)
		}, []outcome{{none, announced}, {first, nil}}},
		{"retirement", func(artifactID string) error {
			return joinedWrite(service, func(ctx context.Context) error {
				_, err := RetireDocument(ctx, ledgerFrom(ctx).tx, artifactID, alice, "The test retires it.")
				return err
			})
		}, []outcome{{none, map[string]int64{documentRemovedChannel: 1}}, {first, nil}}},
	} {
		for _, commit := range sender.outcomes {
			number++
			artifactID := createIssueDocument(t, database, number, "Line 1.\n")
			writer := newProofHistory(t, crdt.ClientID(990+number))
			appendUpdates(t, NewPgVersioned(database), artifactID,
				writer.write("Line 1.\n"),
				writer.write("Line 1.\n\nLine 2.\n"))
			if _, err := database.Pool.Exec(ctx, `insert into refused_commits (artifact_id, step) values ($1, $2)`, artifactID, commit.refused); err != nil {
				t.Fatalf("name the document whose commit is refused: %v", err)
			}
			var err error
			rose := roomSyncRise(t, registry, func() { err = sender.send(artifactID) })
			if commit.refused == none && err != nil {
				t.Fatalf("the %s: %v", sender.name, err)
			}
			if commit.refused != none && (err == nil || !strings.Contains(err.Error(), refusal)) {
				t.Fatalf("the %s with %s commit refused answered %v, want %q", sender.name, commit.refused, err, refusal)
			}
			if !maps.Equal(rose, commit.want) {
				t.Errorf("the %s (commit refused: %s) raised %v, want %v", sender.name, commit.refused, rose, commit.want)
			}
		}
	}
}

type roomTrip struct {
	received, returned time.Time
	outcome            string
}

func roundTrips(service *Service) func() []roomTrip {
	var mu sync.Mutex
	var observed []roomTrip
	service.metered.roundTripped = func(received, returned time.Time, outcome string) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, roomTrip{received: received, returned: returned, outcome: outcome})
	}
	return func() []roomTrip {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(observed)
	}
}

func roundTripService(t *testing.T) (service *Service, room string, browser *docstest.Peer, observed func() []roomTrip, registry *metrics.Registry) {
	t.Helper()
	database := storetest.Open(t)
	room = createDocument(t, database, "# First")
	registry = metrics.New()
	service = newMeteredService(t, database, registry)
	observed = roundTrips(service)
	seedServiceText(t, service, room, "before")
	browser = connectBrowser(t, newTestServer(t, service).URL, room, "carol")
	return service, room, browser, observed, registry
}

func awaitRoundTrips(t *testing.T, observed func() []roomTrip, n int, what string) []roomTrip {
	t.Helper()
	return testwait.Until(t, what, func() ([]roomTrip, bool) {
		read := observed()
		return read, len(read) >= n
	})
}

func roundTripCount(t *testing.T, registry *metrics.Registry, outcome string) float64 {
	t.Helper()
	return sampleOf(t, registry, roomRoundTripSeconds, roomRoundTripSeconds+"_count", `{outcome="`+outcome+`"}`)
}

func roundTripSum(t *testing.T, registry *metrics.Registry, outcome string) float64 {
	t.Helper()
	return sampleOf(t, registry, roomRoundTripSeconds, roomRoundTripSeconds+"_sum", `{outcome="`+outcome+`"}`)
}

// The room round trip runs from the document socket's receipt of a browser's update (the
// awareness filter's stamp, connectionState.received) to the return of the hook that applies it
// (onPeerUpdate), observed once per update by ygo's verdict on it.
//
//nolint:paralleltest // Reads process-wide goroutine stacks and measures 600 ms wall-clock waits.
func TestRoomRoundTripEndsWhenTheEditorIsAnswered(t *testing.T) {
	holdPastTheBuffer := func(t *testing.T, service *Service, room string, browser *docstest.Peer, observed func() []roomTrip) (unlock func()) {
		t.Helper()
		unlock = holdDocumentLock(t, service.store, room)
		before := len(observed())
		editAsBrowser(t, service, room, browser, "before, edited\n")
		awaitRoundTrips(t, observed, before+1, "the first edit's round trip")
		testwait.Until(t, "the worker's append to wait on the document's lock", func() (string, bool) {
			return "no append waits", waitingAdvisoryLocks(t, service.store) > 0
		})
		live := service.srv.GetDoc(room)
		fillPersistBuffer(live)
		live.Transact(func(tx *crdt.Transaction) { tx.GetMap("backpressure").Set(tx, "queued", true) }, "peer")
		return unlock
	}
	const hold = 700 * time.Millisecond

	t.Run("an update held 600 ms at awaitPersistence counts the wait once", func(t *testing.T) {
		service, room, browser, observed, registry := roundTripService(t)
		unlock := holdPastTheBuffer(t, service, room, browser, observed)
		before, applied, summed := len(observed()), roundTripCount(t, registry, roundTripApplied), roundTripSum(t, registry, roundTripApplied)
		sent := time.Now()
		recorded, unsubscribe := sendAsBrowser(t, service, room, browser, "before, edited\n\nafter\n")
		defer unsubscribe()
		testwait.Until(t, "the browser's read loop to wait in ygo's awaitPersistence", func() (string, bool) {
			return "no read loop waits", readLoopWaitsOnPersistence()
		})
		testwait.Span(t, time.Until(sent.Add(hold)), "the update's wait at awaitPersistence is the span the round trip must cover")
		released := time.Now()
		unlock()
		testwait.Receive(t, "the room to apply the update once its persistence moved", recorded)
		trips := awaitRoundTrips(t, observed, before+1, "the held update's round trip")
		elapsed := time.Since(sent)
		if len(trips) != before+1 {
			t.Fatalf("the held update gave %d round trips, want one", len(trips)-before)
		}
		trip := trips[before]
		if released.Sub(trip.received) < 600*time.Millisecond {
			t.Fatalf("the update's receipt was stamped %v before the release, want at least 600ms: the test did not hold the wait", released.Sub(trip.received))
		}
		if !trip.returned.After(released) || trip.outcome != roundTripApplied {
			t.Errorf("the round trip returned %v after the release under %q, want after it under %q", trip.returned.Sub(released), trip.outcome, roundTripApplied)
		}
		if got := roundTripCount(t, registry, roundTripApplied) - applied; got != 1 {
			t.Errorf("the histogram counted %v applied round trips for the update, want 1", got)
		}
		if took := roundTripSum(t, registry, roundTripApplied) - summed; took < 0.6 || took > elapsed.Seconds() {
			t.Errorf("the histogram recorded %vs for the held update, want at least the 0.6s it was held and at most the %v since it was sent", took, elapsed)
		}
		if took := trip.returned.Sub(trip.received); took < 600*time.Millisecond {
			t.Errorf("the round trip took %v, want at least 600ms", took)
		}
	})

	t.Run("each of two updates sent back to back starts at its own receipt", func(t *testing.T) {
		service, room, browser, observed, _ := roundTripService(t)
		unlock := holdPastTheBuffer(t, service, room, browser, observed)
		before := len(observed())
		sent := time.Now()
		firstRecorded, unsubscribeFirst := sendAsBrowser(t, service, room, browser, "before, edited\n\nfirst\n")
		defer unsubscribeFirst()
		secondRecorded, unsubscribeSecond := sendAsBrowser(t, service, room, browser, "before, edited\n\nfirst\n\nsecond\n")
		defer unsubscribeSecond()
		testwait.Until(t, "the browser's read loop to wait in ygo's awaitPersistence", func() (string, bool) {
			return "no read loop waits", readLoopWaitsOnPersistence()
		})
		testwait.Span(t, time.Until(sent.Add(hold)), "the first update's wait at awaitPersistence holds the second unread")
		unlock()
		testwait.Receive(t, "the first update applied", firstRecorded)
		testwait.Receive(t, "the second update applied", secondRecorded)
		trips := awaitRoundTrips(t, observed, before+2, "both updates' round trips")
		first, second := trips[before], trips[before+1]
		if first.returned.Sub(first.received) < 600*time.Millisecond {
			t.Errorf("the first update's round trip took %v, want at least 600ms", first.returned.Sub(first.received))
		}
		if second.received.Before(first.returned) {
			t.Errorf("the second update's receipt was stamped %v before the first's hook returned: it is not its own", first.returned.Sub(second.received))
		}
		if took := second.returned.Sub(second.received); took >= 600*time.Millisecond {
			t.Errorf("the second update's round trip took %v, the first's wait in it", took)
		}
	})

	t.Run("an append held after the hook is not in the round trip, and the answer waits for it", func(t *testing.T) {
		database := storetest.Open(t)
		room := createDocument(t, database, "# First")
		service := newMeteredService(t, database, metrics.New())
		observed := roundTrips(service)
		seedServiceText(t, service, room, "before")
		server := newTestServer(t, service)
		version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
		connection := mustDialPage(t, server.URL, room, page(version, creatable))
		if !tokenWritable(t, connection, room, strconv.Itoa(version)) {
			t.Fatal("a current page was authenticated read-only")
		}
		unlock := holdDocumentLock(t, service.store, room)
		before := len(observed())
		statuses := make(chan uint64, 1)
		read := make(chan error, 1)
		go func() { read <- readSyncStatus(t, connection, statuses) }()
		sendProbe(t, connection, room)
		trips := awaitRoundTrips(t, observed, before+1, "the update's round trip while its append is held")
		testwait.Until(t, "the update's append to wait on the document's lock", func() (string, bool) {
			return "no append waits", waitingAdvisoryLocks(t, service.store) > 0
		})
		if took := trips[before].returned.Sub(trips[before].received); took >= 100*time.Millisecond || trips[before].outcome != roundTripApplied {
			t.Errorf("with the append held after the hook the round trip took %v under %q, want under 100ms, applied", took, trips[before].outcome)
		}
		select {
		case flag := <-statuses:
			t.Fatalf("the page was answered %d while its update's append was held, want no answer until it is stored (Server.AnswerOnceStored)", flag)
		default:
		}
		unlock()
		if err := testwait.Receive(t, "the page's answer once its update is stored", read); err != nil {
			t.Fatalf("read the page's answer: %v", err)
		}
		if flag := <-statuses; flag != 1 {
			t.Errorf("the page's update was answered %d once stored, want 1", flag)
		}
	})

	t.Run("the verdict follows ygo's, and a connection the filter never stamped gives none", func(t *testing.T) {
		service, room, _, observed, registry := roundTripService(t)
		doc := service.srv.GetDoc(room)
		stamped := func() context.Context {
			return context.WithValue(context.Background(), connectionContextKey{}, &connectionState{received: time.Now()})
		}
		before := len(observed())
		applied, refused := roundTripCount(t, registry, roundTripApplied), roundTripCount(t, registry, roundTripRefused)
		drained := fmt.Errorf("apply: %w", crdt.ErrApplyCheckDrain)
		if err := service.onPeerUpdate(ygws.PeerUpdateInfo{Room: room, Doc: doc, Context: stamped()}, func() error { return drained }); !errors.Is(err, crdt.ErrApplyCheckDrain) {
			t.Fatalf("the hook answered %v, want the drain's refusal", err)
		}
		if got := roundTripCount(t, registry, roundTripApplied) - applied; got != 1 || roundTripCount(t, registry, roundTripRefused) != refused {
			t.Errorf("an update whose apply refused only the drain counted %v applied and %v refused, want 1 applied", got, roundTripCount(t, registry, roundTripRefused)-refused)
		}
		failed := errors.New("the update does not decode")
		_ = service.onPeerUpdate(ygws.PeerUpdateInfo{Room: room, Doc: doc, Context: stamped()}, func() error { return failed })
		if got := roundTripCount(t, registry, roundTripRefused) - refused; got != 1 {
			t.Errorf("an update whose apply failed counted %v refused, want 1", got)
		}
		unstamped := context.WithValue(context.Background(), connectionContextKey{}, &connectionState{})
		for _, ctx := range []context.Context{nil, context.Background(), unstamped} {
			if err := service.onPeerUpdate(ygws.PeerUpdateInfo{Room: room, Doc: doc, Context: ctx}, func() error { return nil }); err != nil {
				t.Fatalf("the hook on a connection the filter never stamped answered %v", err)
			}
		}
		if got := len(observed()) - before; got != 2 {
			t.Errorf("the hook observed %d round trips, want the 2 of stamped connections and none of the 3 unstamped", got)
		}
	})

	t.Run("server-made updates give none", func(t *testing.T) {
		service, room, browser, observed, _ := roundTripService(t)
		before := len(observed())
		editAsBrowser(t, service, room, browser, "before, by carol\n")
		awaitRoundTrips(t, observed, before+1, "the browser's round trip")
		if _, err := joinedApplyOps(service, room, []model.EditOp{{Op: "insert", After: "end", Markdown: "A live write."}},
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("a live write: %v", err)
		}
		service.srv.GetDoc(room).Transact(func(tx *crdt.Transaction) { tx.GetMap("server-made").Set(tx, "key", "value") }, "peer")
		requireRoomAnswers(t, browser, "the browser's socket after the server-made updates")
		if got := len(observed()) - before; got != 1 {
			t.Errorf("a browser's edit, a live write and a commit the server made gave %d round trips, want the browser's one", got)
		}
	})
}

func readSyncStatus(t *testing.T, connection *gws.Conn, statuses chan<- uint64) error {
	_ = connection.SetReadDeadline(socketDeadline(t))
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			return err
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			return fmt.Errorf("read the Hocuspocus document name: %w", err)
		}
		kind, err := decoder.ReadVarUint()
		if err != nil {
			return fmt.Errorf("read the Hocuspocus message type: %w", err)
		}
		if kind != 8 {
			continue
		}
		flag, err := decoder.ReadVarUint()
		if err != nil {
			return fmt.Errorf("read the SyncStatus: %w", err)
		}
		statuses <- flag
		return nil
	}
}
