package markowner_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markowner"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	orderC = "cccccccccccccccccccccccccccccccc"
	orderD = "dddddddddddddddddddddddddddddddd"
	orderX = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

func (r *rig) waitsFor(id string) []byte {
	return r.encoded(native.Answer{ID: id, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)})
}

func (r *rig) markData(id, state, reason string) []byte {
	data, err := native.EncodeMark(native.Mark{State: state, ID: id, At: time.Now(), Reason: reason})
	require.NoError(r, err)
	return data
}

// process is one process of the owner. Its reader of the answers of mail brings only what mail holds, where that is set. asks runs
// before each question for the store's identity.
type process struct {
	*hub
	mail chan markstore.Look
	asks func()
}

func (p *process) Changes(ctx context.Context, kind string, wait time.Duration) (markstore.Brought, error) {
	if p.mail == nil || kind != native.MarkKindMail {
		return p.hub.Changes(ctx, kind, wait)
	}
	select {
	case look := <-p.mail:
		return markstore.Brought{Looks: []markstore.Look{look}, IsThrough: true}, nil
	case <-time.After(wait):
		return markstore.Brought{IsThrough: true}, nil
	case <-ctx.Done():
		return markstore.Brought{}, ctx.Err()
	}
}

func (p *process) Store(ctx context.Context) (string, error) {
	if p.asks != nil {
		p.asks()
	}
	return p.hub.Store(ctx)
}

func (r *rig) loopOf(keys markowner.Keys) *markowner.Loop {
	return markowner.New(keys, r.record, markowner.Options{
		Passed: func(error) {}, Failed: func(error) {}, Unreadable: func(string) {}, Stalled: func(string, *markstore.Behind) {},
	})
}

func (r *rig) set(change func()) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.record.mu.Lock()
	defer r.record.mu.Unlock()
	change()
}

func (r *rig) tenMinutes() {
	for range 20 {
		r.after(markowner.PassEvery)
		r.record.changes(reportsBack)
	}
}

// endStored is the end that the key of the mark holds.
func (r *rig) endStored() (id, reason string) {
	mark, err := native.DecodeMark(r.hub.values[keyOf(native.MarkKindMark, session)].Data)
	if err != nil || mark.State != native.MarkStateEnded {
		return "", ""
	}
	return mark.ID, mark.Reason
}

// other runs a second process whose reader of mail brings only what it is given.
func (r *rig) other() (other *process, loop *markowner.Loop, stop func()) {
	other = &process{hub: r.hub, mail: make(chan markstore.Look, 10)}
	ctx, cancel := context.WithCancel(r.Context())
	done := make(chan struct{})
	loop = r.loopOf(other)
	go func() { defer close(done); loop.Run(ctx) }()
	r.after(time.Second)
	return other, loop, func() { cancel(); <-done }
}

// An answer to C could not be noted, and waits on the list. The program suspends the agent, and no server answers until it gives
// that suspend up. The process runs all along.
func TestAnAnswerSurvivesASuspendThatIsGivenUp(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for _, name := range []string{"no suspend", "the suspend comes after a pass has listed the agents", "the answer comes while the agent is suspending"} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true; r.record.agents[session] = marks.Agent{} }, func(r *rig) {
				r.after(time.Second)
				isNoted, suspended := false, make(chan struct{})
				suspend := func() {
					r.record.changes(marks.Agent.Suspend)
					r.set(func() { r.isDown = true })
					close(suspended)
				}
				switch name {
				case "no suspend":
					r.set(func() { r.record.saveErr = errors.New("no database") })
					r.puts(mail, r.waitsFor(orderC))
					r.after(time.Second)
					r.set(func() { r.record.saveErr = nil })
					close(suspended)
				case "the answer comes while the agent is suspending":
					suspend()
					r.puts(mail, r.waitsFor(orderC))
				default:
					r.set(func() { r.record.saveErr = errors.New("no database") })
					r.puts(mail, r.waitsFor(orderC))
					r.after(time.Second)
					isListed := false
					r.set(func() {
						r.record.saveErr = nil
						r.record.before = func(call, _ string) {
							if isListed = isListed || call == "sessions"; isListed && call == "load" && !isNoted {
								isNoted = true
								suspend()
							}
						}
					})
				}
				<-suspended
				r.after(20 * time.Second)
				if name != "no suspend" {
					require.True(r, r.record.get().MayHaveAnswers, "the record says that one can be left")
					r.record.changes(marks.Agent.Start)
				}
				r.set(func() { r.isDown = false })
				r.tenMinutes()
				id, _ := r.endStored()
				r.failures = nil
				require.Equal(r, orderC, id, "the answer to C waits for its end")
			})
		})
	}
}

// Forty rows whose saves never answer stand before a healthy one on the list.
func TestRowsThatNeverAnswerDoNotStarveTheList(t *testing.T) {
	t.Parallel()
	for name, count := range map[string]int{"one such row": 1, "forty such rows": 40} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) {
				r.keepsAnswers = true
				r.record.agents = map[string]marks.Agent{"z": {}}
				for n := range count {
					r.record.agents[fmt.Sprintf("a%02d", n)] = marks.Agent{}
				}
			}, func(r *rig) {
				r.after(time.Second)
				r.set(func() { r.record.saveErr = errors.New("no database") })
				for name := range r.record.agents {
					r.puts(keyOf(native.MarkKindMail, name), r.waitsFor(orderC))
				}
				r.after(5 * time.Second)
				r.set(func() { r.record.saveErr = nil })
				r.record.hang(func(call, name string) bool { return call == "save" && strings.HasPrefix(name, "a") })
				began, noted := time.Now(), time.Duration(0)
				for time.Since(began) < 10*time.Minute && noted == 0 {
					r.after(time.Second)
					r.record.mu.Lock()
					if !r.record.agents["z"].IsAtRest() {
						noted = time.Since(began)
					}
					r.record.mu.Unlock()
				}
				r.failures = nil
				require.NotZero(r, noted, "the healthy row is never tried")
			})
		})
	}
}

// A process has found both answers gone two times, and is about to save that the record is at rest. An answer to D comes, and the
// reader brings it to another process alone, or to the same one.
func TestAnAnswerThatOnlyTheOtherProcessHears(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, isOther := range map[string]bool{"the other process hears it": true, "the same process hears it": false} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.after(time.Second)
				other, _, stop := r.other()
				reached := false
				r.set(func() {
					r.revision = 9
					r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9}
					r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true}
					r.record.version[session]++
					r.record.before = func(call, _ string) {
						if call != "save" || reached {
							return
						}
						reached = true
						r.hub.mu.Lock()
						r.revision++
						look := markstore.Look{Key: mail, Found: marks.Found{Data: r.waitsFor(orderD), Revision: r.revision}}
						r.values[mail] = look.Found
						r.hub.mu.Unlock()
						if isOther {
							other.mail <- look
						} else {
							r.news[native.MarkKindMail] <- look
						}
						time.Sleep(time.Second)
					}
				})
				// Only the process of the rig looks now.
				_ = r.loop.Look(r.Context(), session)
				r.after(6 * time.Second)
				_ = r.loop.Look(r.Context(), session)
				r.after(3 * time.Second)
				r.tenMinutes()
				id, _ := r.endStored()
				stop()
				r.failures = nil
				require.True(r, reached)
				require.Equal(r, orderD, id, "the answer to D waits for its end")
			})
		})
	}
}

// Somebody else has ended D, and the owner has not written that end again yet. It does so with the same id and reason, before
// anything else takes its place.
func TestTheOwnerWritesTheEndOfSomebodyElseAgain(t *testing.T) {
	t.Parallel()
	mark, mail, roles := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session), keyOf(native.MarkKindRoles, session)
	noted := marks.Agent{MarkID: orderD, OpenID: orderC, MarkStore: "one", MarkEndedAs: native.MarkEndMoved, MayHaveAnswers: true}
	for name, row := range map[string]struct {
		record marks.Agent
		does   func(*rig)
	}{
		"the record has noted it": {noted, func(r *rig) {}},
		"another process looks first, at a server that is behind": {noted, func(r *rig) {
			r.values[roles] = marks.Found{Data: r.encoded(native.Answer{ID: orderC, State: native.AnswerStateNone}), Revision: 6}
			r.next[mark] = []marks.Found{{Data: r.markData(orderX, native.MarkStateEnded, native.MarkEndResumed), Revision: 3}}
			r.next[mail] = []marks.Found{{Data: r.waitsFor(orderX), Revision: 2}}
		}},
		"the record says only that an answer can be left, and fan-out reads that end": {marks.Agent{MayHaveAnswers: true}, func(r *rig) {
			r.values[mail] = marks.Found{Data: r.waitsFor(orderD), Revision: 7}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var ends []string
			begins(t, func(r *rig) {
				r.keepsAnswers = true
				r.revision = 9
				r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateEnded, native.MarkEndMoved), Revision: 9}
				r.record.agents[session] = row.record
				row.does(r)
				r.overtakes = func(_ string, _ markstore.Look, m native.Mark) {
					ends = append(ends, m.ID[:1]+" "+m.State+" "+m.Reason)
				}
			}, func(r *rig) {
				r.after(markowner.PassEvery + 10*time.Second)
				// Fan-out and the role service read what is there.
				r.keeps(false)
				for range 6 {
					r.after(markowner.PassEvery)
					r.record.changes(reportsBack)
				}
				r.failures = nil
				isAgain := false
				for _, end := range ends {
					isAgain = isAgain || end == "d ended moved"
					require.True(r, isAgain || !strings.HasPrefix(end, "c"), "the end of C takes the place of one that the owner has not written again")
				}
				require.True(r, isAgain, "the owner has not written that end again")
			})
		})
	}
}

// The reason outlives a refused write and the loss of the key, and a write whose answer was lost and a deletion.
func TestTheReasonOfAnEndOutlivesARefusedWrite(t *testing.T) {
	t.Parallel()
	mark, mail := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session)
	for name, row := range map[string]struct {
		record marks.Agent
		wants  string
		does   func(*rig)
	}{
		"a mark that was found, its rewrite refused, and its key lost": {marks.Agent{FoundID: orderD, ReportID: "1", MayHaveAnswers: true}, native.MarkEndMoved, func(r *rig) {
			r.set(func() {
				r.isFull = true
				r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateEnded, native.MarkEndMoved), Revision: 9}
			})
			r.record.changes(reportsBack)
			r.after(markowner.PassEvery + time.Second)
			r.loses(native.MarkKindMark)
			r.set(func() { r.isFull = false })
		}},
		"its own end has landed unheard, and the owner deletes the agent": {marks.Agent{MarkID: orderD, MarkStore: "one", MayHaveAnswers: true}, native.MarkEndResumed, func(r *rig) {
			r.set(func() {
				r.unheard = 1
				r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateStands, ""), Revision: 9}
			})
			_ = r.loop.Look(r.Context(), session)
			r.record.changes(marks.Agent.Delete)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.after(time.Second)
				r.set(func() {
					r.revision = 9
					r.values[mail] = marks.Found{Data: r.waitsFor(orderD), Revision: 7}
					r.record.agents[session] = row.record
					r.record.version[session]++
				})
				row.does(r)
				for range 6 {
					r.after(markowner.PassEvery)
				}
				id, reason := r.endStored()
				r.failures = nil
				require.Equal(r, []string{orderD, row.wants}, []string{id, reason})
			})
		})
	}
}

// Another process has set the reader of the marks back. It goes on, from low numbers.
func TestAReplayThatGoesOnIsNotToldAsAStandstill(t *testing.T) {
	t.Parallel()
	for name, numbers := range map[string][]uint64{"set back": {1000, 1, 2, 3, 4, 5, 6}, "never set back": {1000, 1001, 1002, 1003, 1004, 1005, 1006}} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) {
				for _, number := range numbers {
					r.behind = append(r.behind, &markstore.Behind{Pending: 3, Delivered: number})
				}
				r.behind = append(r.behind, nil)
			}, func(r *rig) {
				r.after(markowner.PassEvery + 20*time.Second)
				r.failures = nil
				require.Empty(r, r.stalled, "it goes on")
			})
		})
	}
}

// The agent is suspending. Two looks find no answer, and the owner asks for the store's identity before it names the first mark. In
// that moment its reader brings an answer to C.
func TestNoFirstMarkBesideAnAnswerSeenWhileTheStoreIsAsked(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, number := range map[string]uint64{"an answer comes then": 20, "one comes from a store that was made again": 3, "one comes with the last number of all": 9, "nothing comes": 0} {
		isBrought := number > 0
		t.Run(name, func(t *testing.T) {
			var keys *process
			begins(t, func(r *rig) {
				r.keepsAnswers = true
				r.revision = 9
				r.values[mail] = marks.Found{Revision: 9}
				keys = &process{hub: r.hub}
				r.loop = r.loopOf(keys)
			}, func(r *rig) {
				r.after(markowner.PassEvery - 8*time.Second)
				r.record.changes(marks.Agent.Suspend)
				_ = r.loop.Look(r.Context(), session)
				r.after(100 * time.Millisecond)
				reached := 0
				r.set(func() {
					keys.asks = func() {
						if reached++; reached > 1 || !isBrought {
							return
						}
						r.hub.mu.Lock()
						r.revision++
						r.values[mail] = marks.Found{Data: r.waitsFor(orderC), Revision: number}
						r.news[native.MarkKindMail] <- markstore.Look{Key: mail, Found: r.values[mail]}
						r.hub.mu.Unlock()
						time.Sleep(200 * time.Millisecond)
					}
				})
				r.after(6500 * time.Millisecond)
				key, err := native.DecodeMark(r.hub.values[keyOf(native.MarkKindMark, session)].Data)
				r.failures = nil
				require.NotZero(r, reached)
				require.Equal(r, !isBrought, err == nil && key.State == native.MarkStateStands, "whether a first mark goes up")
			})
		})
	}
}

// The owner's record has come back from before the suspend with mark D, and somebody else has ended D as moved. The owner writes that
// end again with its reason, whatever goes up before it. An agent that starts gets a new mark at once, which protects its mail and its
// role until it has reported back. A suspend without a mark is given up, and the next one gets its mark.
func TestARestoredRecordKeepsTheEndOfSomebodyElse(t *testing.T) {
	t.Parallel()
	mark, roles := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindRoles, session)
	for name, row := range map[string]struct {
		record               marks.Agent
		isAnswered, protects bool
	}{
		"starting, and the record names D":                 {marks.Agent{State: marks.AgentStarting, ReportID: "1", MarkID: orderD, MarkStore: "one", MayHaveAnswers: true}, true, false},
		"starting, from before D":                          {marks.Agent{State: marks.AgentStarting, ReportID: "1", MayHaveAnswers: true}, true, true},
		"starting, from before D, and no answer is left":   {marks.Agent{State: marks.AgentStarting, ReportID: "1", MayHaveAnswers: true}, false, true},
		"suspending, from before D":                        {marks.Agent{State: marks.AgentSuspending, MayHaveAnswers: true}, true, false},
		"suspending, from before D, and no answer is left": {marks.Agent{State: marks.AgentSuspending}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			var writes []string
			begins(t, func(r *rig) {
				r.keepsAnswers = true
				r.revision = 9
				r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateEnded, native.MarkEndMoved), Revision: 9}
				if row.isAnswered {
					r.values[roles] = marks.Found{Data: r.encoded(native.Answer{ID: orderD, State: native.AnswerStateNone}), Revision: 7}
				}
				r.record.agents[session] = row.record
				r.overtakes = func(_ string, _ markstore.Look, m native.Mark) {
					id := "new"
					if m.ID == orderD {
						id = "D"
					}
					writes = append(writes, id+" "+m.State+" "+m.Reason)
				}
			}, func(r *rig) {
				r.after(20 * time.Second)
				first := slices.Clone(writes)
				for range 12 {
					r.after(markowner.PassEvery)
					r.record.changes(reportsBack)
				}
				r.keeps(false)
				r.set(func() { delete(r.values, roles) })
				r.after(4 * markowner.PassEvery)
				isAtRest := r.record.get().IsAtRest()
				all := slices.Clone(writes)
				r.record.changes(marks.Agent.Suspend)
				_ = r.loop.Look(r.Context(), session)
				r.after(2 * markowner.PassEvery)
				key, _ := native.DecodeMark(r.hub.values[mark].Data)
				r.failures = nil
				require.Contains(r, all, "D ended moved", "the owner writes that end again")
				require.NotContains(r, all, "D ended resumed", "with its reason")
				require.Equal(r, row.protects, slices.Contains(first, "new stands "), "a new mark protects an agent that starts, and no other")
				require.True(r, isAtRest)
				require.Equal(r, native.MarkStateStands, key.State, "the next suspend gets its mark")
			})
		})
	}
}

// A record is at rest although an answer to D is left, as after a restore, and the reader has brought that answer long ago. The program
// suspends the agent, and the owner looks at once. The program gives the suspend up before a second look.
func TestAFirstLookKeepsTheAnswerThatItFinds(t *testing.T) {
	t.Parallel()
	mail, roles := keyOf(native.MarkKindMail, session), keyOf(native.MarkKindRoles, session)
	for name, row := range map[string]struct {
		at, silent native.MarkKeyName
		upTo       time.Duration
	}{
		"given up after 2 s":                           {at: mail, upTo: 2 * time.Second},
		"given up after 2 s, and roles cannot be read": {mail, roles, 2 * time.Second},
		"given up after a pass and its second look":    {at: mail, upTo: markowner.PassEvery + 10*time.Second},
		"given up after a pass without mail":           {roles, mail, markowner.PassEvery + 10*time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) {
				r.keepsAnswers = true
				r.record.agents[session] = marks.Agent{}
				r.values[row.at] = marks.Found{Data: r.waitsFor(orderD), Revision: 7}
			}, func(r *rig) {
				r.after(5 * time.Second)
				isFound := false
				r.set(func() {
					r.silent = func(key native.MarkKeyName) bool {
						isFound = isFound || key == row.at
						return key == row.silent
					}
				})
				r.record.changes(marks.Agent.Suspend)
				_ = r.loop.Look(r.Context(), session)
				r.after(row.upTo)
				require.True(r, isFound)
				if r.record.get().State == marks.AgentSuspending {
					r.record.changes(marks.Agent.Start)
				}
				r.set(func() { r.silent = nil })
				r.tenMinutes()
				id, _ := r.endStored()
				r.failures = nil
				require.Equal(r, orderD, id, "the answer to D waits for its end")
			})
		})
	}
}

// The owner's own end of C is stored, and an answer to C is left at a service that is away. The record owes the end of D too, which
// somebody else has ended. The owner waits for that service, and writes nothing meanwhile.
func TestAnEndThatTheStoreHasTakenIsNotWrittenAgainAndAgain(t *testing.T) {
	t.Parallel()
	mark, mail := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session)
	for name, owed := range map[string][]marks.OwedEnd{"it owes D too": {{ID: orderD, As: native.MarkEndMoved}}, "it owes C alone": nil} {
		t.Run(name, func(t *testing.T) {
			writes := 0
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.after(time.Second)
				r.set(func() {
					r.delay = 20 * time.Millisecond
					r.overtakes = func(string, markstore.Look, native.Mark) { writes++ }
					r.revision = 9
					r.values[mark] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9, Expires: true}
					r.values[mail] = marks.Found{Data: r.waitsFor(orderC), Revision: 7}
					r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true, OwedEnds: owed}
					r.record.version[session]++
				})
				_ = r.loop.Look(r.Context(), session)
				r.after(2 * time.Minute)
				away := writes
				r.keeps(false)
				r.set(func() { delete(r.values, mail) })
				r.after(4 * markowner.PassEvery)
				r.failures = nil
				require.Zero(r, away, "the end of C is there already")
				require.True(r, r.record.get().IsAtRest())
			})
		})
	}
}

// Two processes look at the answers under the same question of the record. One has found none two times and is about to save that. An
// answer to D lands, and the other one finds it by its own look, but cannot save that. The reader brings it to nobody.
func TestAnAnswerThatOnlyALookFindsWhileTheOtherProcessRests(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, fails := range map[string]bool{"its save is refused": true, "its save lands": false} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.after(time.Second)
				_, other, stop := r.other()
				reached := false
				r.set(func() {
					r.revision = 9
					r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9, Expires: true}
					r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true, RestID: "1"}
					r.record.version[session]++
					r.record.before = func(call, _ string) {
						if call != "save" || reached {
							return
						}
						reached = true
						r.set(func() {
							r.revision++
							r.values[mail] = marks.Found{Data: r.waitsFor(orderD), Revision: r.revision}
							if fails {
								r.record.saveErr = errors.New("no database")
							}
						})
						_ = other.Look(r.Context(), session)
						r.set(func() { r.record.saveErr = nil })
					}
				})
				_ = r.loop.Look(r.Context(), session)
				r.after(6 * time.Second)
				_ = r.loop.Look(r.Context(), session)
				r.after(3 * time.Second)
				r.tenMinutes()
				id, _ := r.endStored()
				stop()
				r.failures = nil
				require.True(r, reached)
				require.Equal(r, orderD, id, "the answer to D waits for its end")
			})
		})
	}
}

// A look that found no answer under an earlier question of the record says nothing for the next one. An answer to D has come between
// the two, and one more look misses it.
func TestALookUnderAnEarlierQuestionDoesNotCount(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, isNew := range map[string]bool{"a new question": true, "the same question": false} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.after(time.Second)
				r.set(func() {
					r.revision = 9
					r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9, Expires: true}
					r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true, RestID: "1"}
					r.record.version[session]++
				})
				_ = r.loop.Look(r.Context(), session)
				r.after(time.Second)
				r.set(func() {
					if isNew {
						r.values[mail] = marks.Found{Data: r.waitsFor(orderD), Revision: 12}
						// The look that the owner repeats by itself after 5 s misses it.
						r.next[mail] = make([]marks.Found, 1)
						r.record.agents[session] = r.record.agents[session].Hears().AsksRest()
						r.record.version[session]++
					}
				})
				r.after(7 * time.Second)
				rest := r.record.get().IsAtRest()
				r.tenMinutes()
				id, _ := r.endStored()
				r.failures = nil
				require.Equal(r, !isNew, rest)
				if isNew {
					require.Equal(r, orderD, id)
				}
			})
		})
	}
}

// The agent is suspending, and the record says already that an answer can be left. One process has found none two times and is about to
// save the first mark. The other process hears of an answer to D.
func TestNoFirstMarkBesideAnAnswerThatTheOtherProcessHears(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, isHeard := range map[string]bool{"it hears of one": true, "it hears of none": false} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				other, _, stop := r.other()
				isOpening, reached := false, 0
				r.set(func() {
					r.record.agents[session] = marks.Agent{State: marks.AgentSuspending, MayHaveAnswers: true}
					r.record.version[session]++
				})
				r.set(func() {
					r.record.before = func(call, _ string) {
						// The save after two looks at both answers that found none is the one of the first mark.
						if call != "save" || !isOpening || reached > 0 {
							return
						}
						reached++
						if !isHeard {
							return
						}
						r.hub.mu.Lock()
						r.revision++
						look := markstore.Look{Key: mail, Found: marks.Found{Data: r.waitsFor(orderD), Revision: r.revision}}
						r.values[mail] = look.Found
						r.hub.mu.Unlock()
						other.mail <- look
						time.Sleep(500 * time.Millisecond)
					}
				})
				_ = r.loop.Look(r.Context(), session)
				r.after(time.Second)
				r.set(func() { isOpening = true })
				r.after(8 * time.Second)
				key, err := native.DecodeMark(r.hub.values[keyOf(native.MarkKindMark, session)].Data)
				stands := err == nil && key.State == native.MarkStateStands
				stop()
				r.failures = nil
				require.NotZero(r, reached)
				require.Equal(r, !isHeard, stands)
			})
		})
	}
}

// A pass finds the answer to D at its key, and the save of that is refused. The other process rests then.
func TestWhatAPassFindsIsKeptWhereItsSaveIsRefused(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
		r.after(2 * time.Second)
		r.set(func() {
			r.revision = 9
			r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9, Expires: true}
			r.values[mail] = marks.Found{Data: r.waitsFor(orderD), Revision: 12}
			r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true, RestID: "1"}
			r.record.version[session]++
			r.record.saveErr = errors.New("no database")
		})
		r.after(markowner.PassEvery + time.Second)
		r.set(func() {
			r.record.saveErr = nil
			r.record.agents[session] = r.record.agents[session].Rest()
			r.record.version[session]++
		})
		rest := r.record.get().IsAtRest()
		r.tenMinutes()
		id, _ := r.endStored()
		r.failures = nil
		require.True(r, rest)
		require.Equal(r, orderD, id)
	})
}

// The agent sleeps, and fan-out has ended its mark as moved. An old process of the owner had decided on an end before the servers lost
// the last writes of the store without a word. Its write lands on a number that they have given out again, over fan-out's end. The
// reason and the time of that end are lost. The agent starts all the same.
func TestAnAgentStartsWhereAnOldEndHasReplacedTheOneOfItsMark(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for name, isSame := range map[string]bool{"an old end of the same mark": true, "an old end of another mark": false} {
		t.Run(name, func(t *testing.T) {
			begins(t, nil, func(r *rig) {
				r.freezes()
				asleep := r.record.get().MarkID
				id := orderX
				if isSame {
					id = asleep
				}
				r.set(func() {
					r.revision++
					r.values[mark] = marks.Found{Data: r.markData(asleep, native.MarkStateEnded, native.MarkEndMoved), Revision: r.revision}
				})
				_, err := r.hub.Set(r.Context(), r.hub.store, markstore.Look{Key: mark, Found: r.values[mark]}, native.Mark{State: native.MarkStateEnded, ID: id, At: time.Now(), Reason: native.MarkEndGaveUp})
				require.NoError(r, err)
				r.after(markowner.PassEvery + 10*time.Second)
				require.Equal(r, marks.AgentStarting, r.record.get().State)
				stands, _ := native.DecodeMark(r.hub.values[mark].Data)
				require.Equal(r, native.MarkStateStands, stands.State, "a new mark keeps its role until it has reported back")
				r.record.changes(reportsBack)
				r.tenMinutes()
				require.True(r, r.record.get().IsAtRest())
			})
		})
	}
}

// The agent sleeps. The reader brings that mail waits, or an end by somebody else, and the record cannot be written just then. From then
// on no server can read that key, and after such an end none of the session's keys, and no reader brings any again. The owner goes by
// what it has heard, also where a server that is behind has shown since that nothing is there or that nothing waits, for this mark or for
// an earlier one, and where the owner has worked that off by then.
func TestAWakeThatNoRecordTookOutlivesItsKey(t *testing.T) {
	t.Parallel()
	shows := []string{"nothing more", "nothing waits for its mark", "nothing waits for an earlier one", "something waits for an earlier one",
		"nothing at all", "nothing waits for an earlier one, and the record can be read before it can be saved"}
	for kind, after := range map[string][]string{native.MarkKindMail: shows, native.MarkKindRoles: shows, native.MarkKindMark: shows[:1]} {
		for _, shown := range after {
			begins(t, nil, func(r *rig) {
				r.freezes()
				key, is := keyOf(kind, session), r.record.get()
				r.set(func() {
					r.record.saveErr = errors.New("no database")
					r.silent = func(at native.MarkKeyName) bool { return at == key || kind == native.MarkKindMark }
					r.isDeaf = kind == native.MarkKindMark
					r.revision++
				})
				data := r.waitsFor(is.MarkID)
				if kind == native.MarkKindMark {
					data = r.markData(is.MarkID, native.MarkStateEnded, native.MarkEndMoved)
				}
				r.news[kind] <- markstore.Look{Key: key, Found: marks.Found{Data: data, Revision: r.revision}}
				r.after(time.Second)
				require.Equal(r, marks.AgentSuspended, r.record.get().State)
				if shown != shows[0] {
					r.set(func() { r.record.loadErr = errors.New("no database") })
					later := map[string][]byte{
						shows[1]: r.answer(kind, native.Answer{ID: is.MarkID, State: native.AnswerStateNone}),
						shows[2]: r.answer(kind, native.Answer{ID: orderC, State: native.AnswerStateNone}),
						shows[3]: r.waitsFor(orderC),
						shows[5]: r.answer(kind, native.Answer{ID: orderC, State: native.AnswerStateNone}),
					}[shown]
					r.news[kind] <- markstore.Look{Key: key, Found: marks.Found{Data: later, Revision: 1}}
					r.after(time.Second)
				}
				if shown == shows[5] {
					r.set(func() { r.record.loadErr = nil })
					r.after(2 * markowner.PassEvery)
				}
				r.set(func() { r.record.saveErr, r.record.loadErr = nil, nil })
				r.after(3 * markowner.PassEvery)
				r.failures = nil
				require.Equal(r, marks.AgentStarting, r.record.get().State, "the owner goes by what it has read under the key of %s, then %s", kind, shown)
			})
		}
	}
}

// No record can be read since the reader has brought that mail waits, and the key is empty by now, or since a look has found an end by
// somebody else, which stays at its key. A pass asks for the record no more often than for a session of which nobody has heard anything.
func TestAPassTriesWhatNoRecordTookOnce(t *testing.T) {
	t.Parallel()
	loads := map[string]int{}
	for _, what := range []string{"nothing", "a wake", "an end"} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			r.after(markowner.PassEvery)
			count := 0
			r.set(func() {
				r.record.loadErr = errors.New("no database")
				r.record.before = func(call, _ string) {
					if call == "load" {
						count++
					}
				}
				id := r.record.agents[session].MarkID
				r.revision++
				switch what {
				case "a wake":
					r.news[native.MarkKindMail] <- markstore.Look{Key: keyOf(native.MarkKindMail, session), Found: marks.Found{Data: r.waitsFor(id), Revision: r.revision}}
				case "an end":
					r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: r.markData(id, native.MarkStateEnded, native.MarkEndMoved), Revision: r.revision}
				}
			})
			r.removes(native.MarkKindMail)
			r.after(time.Second)
			r.set(func() { count = 0 })
			r.after(3 * markowner.PassEvery)
			r.set(func() { loads[what] = count })
			r.failures = nil
		})
	}
	require.NotZero(t, loads["nothing"])
	require.Equal(t, map[string]int{"nothing": loads["nothing"], "a wake": loads["nothing"], "an end": loads["nothing"]}, loads)
}

// The reader brings an answer to D, and the record of the agent at rest cannot be read. An older value of the same key comes late, one
// that names no mark. The answer to D is still noted once the record can be read.
func TestALateValueWithoutAMarkTakesNoAnswerAway(t *testing.T) {
	t.Parallel()
	roles := keyOf(native.MarkKindRoles, session)
	begins(t, func(r *rig) { r.keepsAnswers = true; r.record.agents[session] = marks.Agent{} }, func(r *rig) {
		r.after(time.Second)
		r.set(func() {
			r.record.loadErr = errors.New("no database")
			r.revision = 9
			r.values[roles] = marks.Found{Data: r.waitsFor(orderD), Revision: 9}
		})
		r.news[native.MarkKindRoles] <- markstore.Look{Key: roles, Found: r.values[roles]}
		r.after(time.Second)
		r.news[native.MarkKindRoles] <- markstore.Look{Key: roles, Found: marks.Found{Data: r.encoded(native.Answer{ID: native.UndecodableMarkID, State: native.AnswerStateNone}), Revision: 7}}
		r.after(time.Second)
		r.set(func() { r.record.loadErr = nil })
		r.tenMinutes()
		id, _ := r.endStored()
		r.failures = nil
		require.Equal(r, orderD, id, "the answer to D waits for its end")
	})
}

// A process is about to write the first mark of a suspend. The servers lose the value that it goes over without a word, and give its
// number to an operator's end. This process of the owner reads that end, and then the mark lands on it. The suspend is given up all the
// same, whatever stands there, and also where no record could be read just then.
func TestAnOperatorsEndCountsOnceItIsRead(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for name, row := range map[string]struct {
		isLook, isDown bool
		between        time.Duration
	}{
		"the reader brings it, and then the mark":                {between: time.Second},
		"the reader brings both at once":                         {},
		"the reader brings both at once, and no record is there": {isDown: true},
		"a look finds it, and no record is there":                {isLook: true, isDown: true, between: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
				r.after(time.Second)
				r.set(func() {
					r.record.agents[session] = marks.Agent{State: marks.AgentSuspending, OpenID: orderC, OpenStore: "one", SuspendedAt: time.Now(), MayHaveAnswers: true}
					r.record.version[session]++
					if row.isDown {
						r.record.loadErr = errors.New("no database")
					}
				})
				end := marks.Found{Data: r.markData(native.UndecodableMarkID, native.MarkStateEnded, native.MarkEndOperator), Revision: 9}
				lands := marks.Found{Data: r.markData(orderC, native.MarkStateStands, ""), Revision: 10}
				put := func(found marks.Found) { r.set(func() { r.values[mark], r.revision = found, found.Revision }) }
				put(end)
				if row.isLook {
					_ = r.loop.Look(r.Context(), session)
				} else {
					r.hub.mu.Lock()
					r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: end}
					if row.between == 0 {
						r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: lands}
					}
					r.hub.mu.Unlock()
				}
				r.after(row.between)
				put(lands)
				if !row.isLook && row.between > 0 {
					r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: lands}
				}
				r.after(time.Second)
				r.set(func() { r.record.loadErr = nil })
				r.after(markowner.PassEvery + 10*time.Second)
				require.NotEqual(r, marks.AgentSuspending, r.record.get().State, "the suspend is over")
				require.False(r, r.record.get().OperatorEndedAt.IsZero())
				r.tenMinutes()
				ended, _ := native.DecodeMark(r.hub.values[mark].Data)
				r.failures = nil
				require.Equal(r, []string{orderC, native.MarkStateEnded}, []string{ended.ID, ended.State}, "no mark stands over an agent at work")
			})
		})
	}
}

// A mark D stands for a session without an agent and without a row. The row that owes its end is there before that end goes out: the save
// after it can fail, and then nothing else says that an answer to D can be left.
func TestTheRowOfASessionWithoutAnAgentComesBeforeItsEnd(t *testing.T) {
	t.Parallel()
	mark, roles := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindRoles, session)
	begins(t, func(r *rig) {
		r.keepsAnswers = true
		r.record.agents = map[string]marks.Agent{}
	}, func(r *rig) {
		r.after(time.Second)
		isRow := false
		r.set(func() {
			r.revision = 9
			r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateStands, ""), Revision: 9}
			r.values[roles] = marks.Found{Data: r.encoded(native.Answer{ID: orderD, State: native.AnswerStateNone}), Revision: 7}
			r.overtakes = func(string, markstore.Look, native.Mark) {
				r.record.mu.Lock()
				defer r.record.mu.Unlock()
				_, isRow = r.record.agents[session]
				r.record.saveErr = errors.New("no database")
			}
		})
		r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: r.values[mark]}
		r.after(time.Second)
		require.True(r, isRow, "the row is there when the end goes out")
		r.set(func() { r.record.saveErr, r.overtakes = nil, nil })
		r.tenMinutes()
		id, reason := r.endStored()
		require.Equal(r, []string{orderD, native.MarkEndDeleted}, []string{id, reason})
		require.False(r, r.record.get().IsAtRest(), "the answer to D is there")
		r.set(func() { delete(r.values, roles) })
		r.keeps(false)
		r.after(4 * markowner.PassEvery)
		r.failures = nil
		require.True(r, r.record.get().IsAtRest())
	})
}

// The owner's own end of C stays while an answer waits for it at a service that is away for three days and more, and the end of D by
// somebody else waits behind it. The end of C must not go by its age before that service is back, and D's comes then.
func TestAnEndThatStaysIsRenewedInTime(t *testing.T) {
	t.Parallel()
	mark, mail := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session)
	begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
		r.after(time.Second)
		away := 0
		var last time.Time
		longest := time.Duration(0)
		r.set(func() {
			last = time.Now()
			r.delay = 20 * time.Millisecond
			r.overtakes = func(string, markstore.Look, native.Mark) {
				away++
				longest, last = max(longest, time.Since(last)), time.Now()
			}
			r.revision = 9
			r.values[mark] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9, Expires: true}
			r.values[mail] = marks.Found{Data: r.waitsFor(orderC), Revision: 7}
			r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true, OwedEnds: []marks.OwedEnd{{ID: orderD, As: native.MarkEndMoved}}}
			r.record.version[session]++
		})
		r.after(native.MarkEndedTTL + 4*markowner.PassEvery)
		longest = max(longest, time.Since(last))
		require.LessOrEqual(r, away, 3)
		r.set(func() { delete(r.values, mail) })
		r.after(4 * markowner.PassEvery)
		id, reason := r.endStored()
		r.failures = nil
		require.Less(r, longest, native.MarkEndedTTL, "the end of C goes by its age while an answer waits for it")
		require.Equal(r, []string{orderD, native.MarkEndMoved}, []string{id, reason})
		require.True(r, r.record.get().IsAtRest())
	})
}

// An operator ends a suspend, and the owner reads that end. The store has lost an earlier value and has given its number out again, so
// the first mark of the suspend, which had read that value, lands over the operator's end. The end that the owner has read counts all
// the same: the suspend is given up, and nobody sleeps under that mark.
func TestAnOperatorsEndThatTheOwnerHasReadCounts(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for name, row := range map[string]struct {
		isAsleep, isRead, byLook, isAnswered bool
	}{
		"suspending, the reader brings it": {isRead: true},
		"suspending, a look finds it":      {isRead: true, byLook: true},
		"asleep, the reader brings it":     {isAsleep: true, isRead: true},
		"asleep, a look finds it":          {isAsleep: true, isRead: true, byLook: true},
		"suspending, its time is answered": {isRead: true, isAnswered: true},
		"suspending, nobody reads it":      {},
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, nil, func(r *rig) {
				if row.isAsleep {
					r.freezes()
				} else {
					r.suspends()
				}
				m := r.record.get().MarkID
				stands := r.hub.values[mark]
				at := time.Now().UTC().Truncate(time.Millisecond)
				if row.isAnswered {
					r.set(func() {
						a := r.record.agents[session]
						a.OperatorEndedAt = at
						r.record.agents[session] = a
						r.record.version[session]++
					})
				}
				data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: m, At: at, Reason: native.MarkEndOperator})
				require.NoError(r, err)
				// Nobody but the one that has read the end hears of what the key holds before the first mark is over it.
				r.set(func() {
					r.revision++
					ended := marks.Found{Data: data, Revision: r.revision}
					r.revision++
					r.values[mark] = marks.Found{Data: stands.Data, Revision: r.revision}
					switch {
					case row.isRead && row.byLook:
						r.next[mark] = []marks.Found{ended}
					case row.isRead:
						r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: ended}
					}
				})
				if row.byLook {
					_ = r.loop.Look(r.Context(), session)
				}
				r.after(time.Second)
				for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
					if r.record.get().State == marks.AgentSuspending {
						r.answers(kind, native.Answer{ID: m, State: native.AnswerStateNone})
					}
				}
				r.after(2 * markowner.PassEvery)
				later := r.record.get().State
				r.failures = nil
				require.Equal(r, row.isRead && !row.isAnswered, later != marks.AgentSuspended, "whether the suspend is given up")
			})
		})
	}
}

// The same while the first mark is still under way: the record has it as open, the key does not. The end is of an earlier mark, or of
// one that nobody can name. Then the first mark lands. It does not stand on, and the next suspend gets its mark.
func TestAnOperatorsEndThatIsReadWhileTheFirstMarkIsUnderWay(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for name, row := range map[string]struct {
		id     string
		byLook bool
	}{
		"of an earlier mark, the reader brings it": {id: orderC},
		"of an earlier mark, a look finds it":      {id: orderC, byLook: true},
		"of no mark that has a name":               {id: native.UndecodableMarkID},
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, nil, func(r *rig) {
				r.after(time.Second)
				at := time.Now().UTC().Truncate(time.Millisecond)
				data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: row.id, At: at, Reason: native.MarkEndOperator})
				require.NoError(r, err)
				r.set(func() {
					r.revision = 12
					ended := marks.Found{Data: data, Revision: 11}
					r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateStands, ""), Revision: 12}
					r.record.agents[session] = marks.Agent{State: marks.AgentSuspending, OpenID: orderD, OpenStore: "one", MayHaveAnswers: true, SuspendedAt: at}
					r.record.version[session]++
					if row.byLook {
						r.next[mark] = []marks.Found{ended}
					} else {
						r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: ended}
					}
				})
				if row.byLook {
					_ = r.loop.Look(r.Context(), session)
				}
				r.after(time.Second)
				first := r.record.get().State
				for range 6 {
					r.after(markowner.PassEvery)
					r.record.changes(reportsBack)
				}
				key, _ := native.DecodeMark(r.hub.values[mark].Data)
				isAtRest := r.record.get().IsAtRest()
				r.failures = nil
				require.NotEqual(r, marks.AgentSuspended, first)
				require.True(r, isAtRest)
				require.Equal(r, native.MarkStateEnded, key.State)
				r.freezes()
			})
		})
	}
}

// The owner reads an end by somebody else and cannot save it at first. The process runs on. Meanwhile the first mark of the suspend
// lands over that end. The owner judges that very end before anything else: it writes nothing at the key, keeps no answer and does not
// freeze the agent before the record has it. Once it can save, the suspend is over.
func TestAnEndThatCouldNotBeSavedIsJudgedFirst(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for name, row := range map[string]struct {
		isAsleep, byLook, isOverwritten, isConflict bool
	}{
		"suspending, by the reader, and the save fails":                 {isOverwritten: true},
		"suspending, by a look, and the save fails":                     {isOverwritten: true, byLook: true},
		"asleep, by the reader, and the save fails":                     {isOverwritten: true, isAsleep: true},
		"asleep, by a look, and the save fails":                         {isOverwritten: true, isAsleep: true, byLook: true},
		"suspending, by the reader, and another process is faster once": {isOverwritten: true, isConflict: true},
		"suspending, by the reader, and the end stays at the key":       {},
	} {
		for _, reason := range []string{native.MarkEndOperator, native.MarkEndMoved} {
			t.Run(name+", "+reason, func(t *testing.T) {
				begins(t, nil, func(r *rig) {
					if row.isAsleep {
						r.freezes()
					} else {
						r.suspends()
					}
					m := r.record.get().MarkID
					stands := r.hub.values[mark]
					at := time.Now().UTC().Truncate(time.Millisecond)
					data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: m, At: at, Reason: reason})
					require.NoError(r, err)
					early, tooSoon := 0, 0
					hasIt := func(a marks.Agent) bool {
						return a.OperatorEndedAt.Equal(at) || slices.Contains(a.OwedEnds, marks.OwedEnd{ID: m, As: reason}) || a.MarkEndedAs == reason
					}
					was := r.record.get()
					watches := func() {
						if now := r.record.agents[session]; !hasIt(now) && (now.State != was.State && now.State == marks.AgentSuspended || now.Mail.Revision != was.Mail.Revision || now.Roles.Revision != was.Roles.Revision) {
							tooSoon++
						}
					}
					r.set(func() {
						if row.isConflict {
							r.record.busy = 1
						} else {
							r.record.saveErr = errors.New("no database")
						}
						r.overtakes = func(string, markstore.Look, native.Mark) {
							if !hasIt(r.record.get()) {
								early++
							}
						}
						r.record.before = func(string, string) {
							r.record.mu.Lock()
							defer r.record.mu.Unlock()
							watches()
						}
						r.revision++
						ended := marks.Found{Data: data, Revision: r.revision}
						r.values[mark] = ended
						if row.isOverwritten {
							r.revision++
							r.values[mark] = marks.Found{Data: stands.Data, Revision: r.revision}
						}
						if row.byLook {
							r.next[mark] = []marks.Found{ended}
						} else {
							r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: ended}
						}
					})
					if row.byLook {
						_ = r.loop.Look(r.Context(), session)
					}
					r.after(3 * time.Second)
					r.set(func() { r.record.saveErr = nil })
					for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
						if r.record.get().State == marks.AgentSuspending {
							r.answers(kind, native.Answer{ID: m, State: native.AnswerStateNone})
						}
					}
					r.after(3 * markowner.PassEvery)
					r.set(watches)
					g := r.record.get()
					r.failures = nil
					require.Zero(r, early, "the owner writes at the key before it has saved the end")
					require.Zero(r, tooSoon, "the owner keeps an answer or freezes the agent before it has saved the end")
					require.NotEqual(r, marks.AgentSuspended, g.State, "the end that the owner has read is dropped")
				})
			})
		}
	}
}

// The servers have lost what the key held. While the owner saves what it needs for the first mark of a suspend, its reader brings an
// operator's end from before that loss. The key is free, and still no mark goes up before the record has that end.
func TestNoMarkGoesUpWhileAnEndWaitsForTheRecord(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for name, at := range map[string]int{"at the first save of the suspend": 1, "at the second one": 2} {
		t.Run(name, func(t *testing.T) {
			begins(t, nil, func(r *rig) {
				r.after(time.Second)
				when := time.Now().UTC().Truncate(time.Millisecond)
				data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: orderC, At: when, Reason: native.MarkEndOperator})
				require.NoError(r, err)
				saves, early := 0, 0
				r.set(func() {
					r.delay = 50 * time.Millisecond
					r.overtakes = func(string, markstore.Look, native.Mark) {
						if saves >= at && !r.record.get().OperatorEndedAt.Equal(when) {
							early++
						}
					}
					r.record.before = func(call, _ string) {
						if call != "save" {
							return
						}
						if saves++; saves == at {
							r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: marks.Found{Data: data, Revision: 9}}
							time.Sleep(20 * time.Millisecond)
						}
					}
				})
				r.record.changes(marks.Agent.Suspend)
				_ = r.loop.Look(r.Context(), session)
				r.after(20 * time.Second)
				g := r.record.get()
				r.failures = nil
				require.Zero(r, early, "the owner writes at the key before it has saved the end")
				require.True(r, g.OperatorEndedAt.Equal(when))
				require.NotEqual(r, marks.AgentSuspended, g.State)
			})
		})
	}
}

// The reader brings two ends of one mark at once, an operator's and then one by fan-out, and the key holds the mark again by then. The
// record takes them one after the other, and both count.
func TestASavedEndTakesNoOtherAway(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	begins(t, nil, func(r *rig) {
		r.freezes()
		m := r.record.get().MarkID
		var reasons []string
		r.set(func() {
			stands := r.values[mark]
			r.overtakes = func(_ string, _ markstore.Look, written native.Mark) { reasons = append(reasons, written.Reason) }
			for _, reason := range []string{native.MarkEndOperator, native.MarkEndMoved} {
				r.revision++
				r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: marks.Found{Data: r.markData(m, native.MarkStateEnded, reason), Revision: r.revision}}
			}
			r.revision++
			r.values[mark] = marks.Found{Data: stands.Data, Revision: r.revision}
		})
		r.tenMinutes()
		r.failures = nil
		require.Contains(r, reasons, native.MarkEndMoved, "the end by fan-out is written again")
		require.Contains(r, reasons, native.MarkEndResumed, "the operator is answered")
	})
}

// A kept end whose time the record has answered by then ends no later suspend.
func TestAKeptEndThatIsAnsweredEndsNoLaterSuspend(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	begins(t, nil, func(r *rig) {
		r.freezes()
		m := r.record.get().MarkID
		at := time.Now().UTC().Truncate(time.Millisecond)
		data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: m, At: at, Reason: native.MarkEndOperator})
		require.NoError(r, err)
		r.set(func() {
			r.record.saveErr = errors.New("no database")
			r.revision++
			r.values[mark] = marks.Found{Data: data, Revision: r.revision}
			r.news[native.MarkKindMark] <- markstore.Look{Key: mark, Found: r.values[mark]}
		})
		r.after(3 * time.Second)
		// Another process has saved that end and brought the agent to rest, and the program suspends it again.
		r.set(func() {
			r.record.saveErr = nil
			r.record.agents[session] = marks.Agent{OperatorEndedAt: at}
			r.record.version[session]++
			r.revision++
			r.values[mark] = marks.Found{Data: r.markData(m, native.MarkStateEnded, native.MarkEndResumed), Revision: r.revision, Expires: true}
		})
		r.removes(native.MarkKindMail)
		r.removes(native.MarkKindRoles)
		r.freezes()
		r.after(3 * markowner.PassEvery)
		r.failures = nil
		require.Equal(r, marks.AgentSuspended, r.record.get().State)
	})
}

// The store of the answers is made anew, and its numbers begin again below those that the owner has seen. An answer there is found
// all the same once two passes are over, however often a look shows its lower number meanwhile.
func TestAnAnswerWithALowerNumberIsFoundInTheEnd(t *testing.T) {
	t.Parallel()
	const a, c = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "cccccccccccccccccccccccccccccccc"
	mail := keyOf(native.MarkKindMail, session)
	begins(t, func(r *rig) {
		r.keepsAnswers = true
		r.revision = 1000
		r.record.agents[session] = marks.Agent{MarkID: a, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true}
		r.values[mail] = marks.Found{Data: r.encoded(native.Answer{ID: a, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 1000}
	}, func(r *rig) {
		r.after(markowner.PassEvery + time.Second)
		require.Equal(r, a, r.record.get().MarkID)
		r.hub.mu.Lock()
		r.values[mail] = marks.Found{Data: r.encoded(native.Answer{ID: c, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 5}
		r.hub.mu.Unlock()
		began := time.Now()
		for time.Since(began) < 10*time.Minute && r.record.get().FoundID != c && r.record.get().MarkID != c {
			_ = r.loop.Look(r.Context(), session)
			r.after(time.Second)
			r.record.changes(reportsBack)
		}
		require.Less(r, time.Since(began), 4*markowner.PassEvery)
		r.failures = nil
	})
}

// The owner has written fan-out's end of D again, and then the record comes back from before that. It is the end of that suspend all the
// same: the agent is started, and the owner does not load the record again and again.
func TestARestoredSuspendMeetsTheOwnersOwnCopyOfItsEnd(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	for _, state := range []marks.AgentState{marks.AgentSuspending, marks.AgentSuspended} {
		for _, isOwners := range []bool{true, false} {
			begins(t, nil, func(r *rig) {
				r.after(time.Second)
				loads := 0
				r.set(func() {
					r.delay, r.revision = 20*time.Millisecond, 9
					r.values[mark] = marks.Found{Data: r.markData(orderD, native.MarkStateEnded, native.MarkEndMoved), Revision: 9, Expires: isOwners}
					r.record.agents[session] = marks.Agent{State: state, MarkID: orderD, MarkStore: "one", MayHaveAnswers: true}
					r.record.version[session]++
					r.record.before = func(call, _ string) {
						if call == "load" {
							loads++
						}
					}
				})
				r.after(2*markowner.PassEvery + time.Second)
				require.NotEqual(r, state, r.record.get().State, "the owner's own copy %t", isOwners)
				require.Less(r, loads, 100)
				r.failures = nil
			})
		}
	}
}

// One process is about to save that the record is at rest. The other one hears of an answer to D then, whose number both have seen
// before, or which is lower since the store of the answers was made again.
func TestALateAnswerCountsWhateverItsNumberIs(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, row := range map[string]struct {
		seen, number uint64
		isRefused    bool
	}{
		"a number of its own":                              {seen: 7, number: 12},
		"the number that was seen":                         {seen: 12, number: 12},
		"a lower number":                                   {seen: 40, number: 2},
		"the number that was seen, and no record is there": {seen: 12, number: 12, isRefused: true},
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.after(time.Second)
				other, _, stop := r.other()
				isReached := false
				r.set(func() {
					r.revision = 50
					r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: r.markData(orderC, native.MarkStateEnded, native.MarkEndResumed), Revision: 9, Expires: true}
					r.values[mail] = marks.Found{Revision: row.seen}
					r.record.agents[session] = marks.Agent{MarkID: orderC, MarkStore: "one", IsMarkOver: true, MayHaveAnswers: true, RestID: "1"}
					r.record.version[session]++
				})
				seen := markstore.Look{Key: mail, Found: marks.Found{Revision: row.seen}}
				other.mail <- seen
				r.news[native.MarkKindMail] <- seen
				r.after(time.Second)
				r.set(func() {
					r.record.before = func(call, _ string) {
						if call != "save" || isReached {
							return
						}
						isReached = true
						look := markstore.Look{Key: mail, Found: marks.Found{Data: r.waitsFor(orderD), Revision: row.number}}
						r.set(func() {
							r.values[mail] = look.Found
							if row.isRefused {
								r.record.saveErr = errors.New("no database")
							}
						})
						other.mail <- look
						time.Sleep(500 * time.Millisecond)
						r.set(func() { r.record.saveErr = nil })
					}
				})
				for range 4 {
					_ = r.loop.Look(r.Context(), session)
					r.after(marks.SecondLookAfter + time.Second)
				}
				r.tenMinutes()
				stop()
				id, _ := r.endStored()
				r.failures = nil
				require.True(r, isReached)
				require.Equal(r, orderD, id, "the answer to D waits for its end")
			})
		})
	}
}
