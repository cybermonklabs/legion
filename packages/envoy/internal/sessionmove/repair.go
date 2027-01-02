package sessionmove

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type verdict int

const (
	isInOrder verdict = iota
	goesOn
	needsRecord
)

func judge(sessionID string, path Path, entry Entry, last *ListEntry) (verdict, *Reason) {
	newest, record := path.newest(), entry.Record
	inLog := loggedChange(sessionID, last)
	switch {
	case entry.later:
		return needsRecord, &laterRecord
	case path.Path == PathUnknown || newest != nil && !isSide(newest.Side):
		return needsRecord, &Reason{"path_unknown", "the sign-in service does not know the word that it stores for the path. Use the release that wrote it"}
	case newest != nil && isOldPath(path.Path) != (newest.Side == native.SideLegacy):
		wanted := native.SideNative
		if isOldPath(path.Path) {
			wanted = native.SideLegacy
		}
		return needsRecord, contradiction(path, wanted)
	case record.Change != nil && record.Change.Place > placeOf(newest):
		return needsRecord, laterThanSignIn("the record", recorded(record.Change), newest)
	case placeOf(inLog) > placeOf(newest):
		return needsRecord, laterThanSignIn("the session's list in the log", inLog, newest)
	case entry.Damage != nil, record.State == native.TransferUnknown:
		return needsRecord, nil
	case record.State == native.TransferOpen && !isBehind(path, record):
		return goesOn, nil
	case record.State != native.TransferOpen && isSame(newest, record.Change):
		return isInOrder, nil
	}
	return needsRecord, nil
}

func isSide(side native.Side) bool { return side == native.SideNative || side == native.SideLegacy }

func laterThanSignIn(who string, change, newest *Change) *Reason {
	return &Reason{"sign_in_is_behind", fmt.Sprintf("%s names %s, and the sign-in service only %s. If that service was restored, give the paths back first: envoy-admin session repair --all", who, changeWords(change), changeWords(newest))}
}

func isBehind(path Path, record native.Transfer) bool {
	newest := path.newest()
	switch {
	case newest == nil:
		return isOldPath(path.Path) == (record.To == native.SideLegacy)
	case newest.TransferID == record.TransferID || isSame(newest, record.Change):
		return false
	case isOwn(record.Change, record):
		return newest.Side != record.To
	}
	return record.To != native.SideLegacy || !isNextToLegacy(path, record.Change)
}

type evidence struct {
	session string
	path    Path
	entry   Entry
	found   reading
	old     OldState

	oldPathEnded bool
}

func (e evidence) isLost() bool {
	return e.entry.Revision == 0 || e.entry.Damage != nil || e.entry.Record.State == native.TransferUnknown
}

func (e evidence) oldSideHasPlace() bool {
	return e.old.Place != nil || errors.Is(e.old.PlaceErr, ErrChanging) || errors.Is(e.old.PlaceErr, ErrOldEnd)
}

func (e evidence) onNative() (stay uint64, served bool) {
	for i := range e.found.entries.Each {
		stay, served = max(stay, e.found.entries.Each[i].stay()), true
	}
	if mark := e.found.mark; mark != nil {
		stay, served = max(stay, mark.Stay), true
	}
	if newest := e.found.newest; newest != nil {
		stay, served = max(stay, newest.Stay), true
	}
	if session := e.found.session; session != nil {
		stay, served = max(stay, session.SetFor), true
	}
	return stay, served
}

func (e evidence) recordedNative() *native.TransferChange {
	record := e.entry.Record
	for _, change := range []*native.TransferChange{dated(record), record.Before} {
		if change != nil && change.Side == native.SideNative && change.Start != nil {
			return change
		}
	}
	return nil
}

func (e evidence) recordedLegacy() *native.TransferChange {
	return dated(native.Transfer{Change: stayOnOldSide(e.entry.Record), OpenedAt: e.entry.Record.OpenedAt})
}

func (e evidence) newRecord(id, link string, now time.Time) native.Transfer {
	newest := e.path.newest()
	record := native.Transfer{State: native.TransferClosed, SessionID: e.session, TransferID: id, To: native.SideLegacy, OpenedAt: now, Log: e.found.log.stream()}
	if newest == nil {
		record.Kept = e.oldSideHasPlace()
		return record
	}
	stay, served := e.onNative()
	if newest.Side == native.SideLegacy && e.staysOnOldSide(stay, served) {
		return e.onOldSide(record)
	}
	record.To = newest.Side
	record.Change = &native.TransferChange{TransferID: newest.TransferID, Place: newest.Place, Link: newest.Link, At: newest.At, Side: newest.Side}
	if newest.Side == native.SideNative {
		if list := e.found.entries.listOf(newest.Place); list != nil {
			record.Change.Start = e.startOfList(list)
			if session := e.found.session; session != nil && session.LostOf == newest.Place {
				record.Change.Start.Lost = mayMiss(newest)
			}
			return record
		}
		if served && stay >= newest.Place {
			taken := Roles{All: true}.sort(e.session, e.old).fitted().taken
			record.Change.Start = e.unknownStart(native.FloorUnknownNoList, taken)
			return record
		}
		record.Before = e.beforeNative()
		record.Kept = record.Before == nil && e.oldSideHasPlace()
	} else {
		record.Before = e.beforeLegacy(stay, served)
	}
	record.State, record.TransferID, record.PathLink = native.TransferOpen, newest.TransferID, link
	return atStep(record, native.TransferStepLogins, now)
}

func mayMiss(change *Change) []native.TransferLoss {
	return []native.TransferLoss{{Since: change.At.Add(-logKeeps), OpenStart: true}}
}

func (e evidence) startOfList(list *ListEntry) *native.TransferStart {
	start := e.unknownStart(native.FloorUnknownStreamReplaced, followedBy(list))
	if from := list.List.From; from != nil {
		if seq, counts := e.found.log.number(from.LogID, from.LogSeq); counts {
			start.Seq, start.Source, start.Reason = seq, native.StartSourceNewSide, ""
		}
	}
	return start
}

func (e evidence) unknownStart(reason native.FloorUnknownReason, topics []string) *native.TransferStart {
	return &native.TransferStart{
		Source: native.StartSourceNone, Reason: reason, Seq: e.found.log.beforeOldest(), Log: e.found.log.stream(), Topics: recordable(topics),
	}
}

func recordable(topics []string) []string {
	size := len("[")
	var held []string
	for _, topic := range topics {
		needed := native.ListedTopicSize(topic)
		if size+needed > native.ListedTopicsMaxBytes || !native.ValidFollowedSubject(topic) || slices.Contains(held, topic) {
			continue
		}
		size += needed
		held = append(held, topic)
	}
	return held
}

func (e evidence) staysOnOldSide(stay uint64, served bool) bool {
	if !e.oldSideHasPlace() {
		return false
	}
	if change := e.recordedNative(); change != nil {
		stay, served = max(stay, change.Place), true
	}
	if e.old.Place == nil || e.old.Place.Stay == 0 {
		return !served
	}
	return stay <= e.old.Place.Stay && (e.recordsStay(e.old.Place.Stay) || hasEnded(e.found.entries.last()))
}

func (e evidence) recordsStay(stay uint64) bool {
	change := e.recordedLegacy()
	return change != nil && change.Stay() == stay
}

func (e evidence) onOldSide(record native.Transfer) native.Transfer {
	newest, place := e.path.newest(), e.old.Place
	switch {
	case place == nil || place.Stay == 0:
	case e.recordsStay(place.Stay):
		record.Change = e.recordedLegacy()
	default:
		start := &native.TransferStart{Seq: place.Seq, Source: place.Source, Log: e.found.log.stream(), Topics: recordable(e.old.Topics)}
		if e.isLost() || e.old.ListErr != nil {
			start.Lost = mayMiss(newest)
		}
		record.Change = &native.TransferChange{Place: min(place.Stay, newest.Place), Side: native.SideLegacy, Start: start}
	}
	return closeOld(record, newest, true)
}

func (e evidence) lastBefore(place uint64, side native.Side) uint64 {
	var last uint64
	for _, change := range e.path.Changes {
		if change.Side == side && change.Place < place {
			last = change.Place
		}
	}
	if last == 0 {
		last = place - 1
	}
	return last
}

func (e evidence) beforeNative() *native.TransferChange {
	newest, place, change := e.path.newest(), e.old.Place, e.recordedLegacy()
	if change != nil && (place == nil || place.Stay == change.Stay()) {
		return change
	}
	stay := e.lastBefore(newest.Place, native.SideLegacy)
	if place != nil {
		stay = place.Stay
	}
	if stay == 0 || stay > newest.Place {
		return nil
	}
	start := e.unknownStart(native.FloorUnknownConsumerMissing, e.old.Topics)
	if e.old.ListErr != nil {
		start.Lost = mayMiss(newest)
	}
	return e.earlier(stay, native.SideLegacy, start)
}

func (e evidence) beforeLegacy(stay uint64, served bool) *native.TransferChange {
	newest := e.path.newest()
	if change := e.recordedNative(); change != nil && change.Place >= stay {
		return change
	}
	if !served {
		stay = e.lastBefore(newest.Place, native.SideNative)
	}
	if stay == 0 {
		return nil
	}
	start := e.unknownStart(native.FloorUnknownNoList, e.old.Topics)
	if list := e.found.entries.listOf(stay); list != nil {
		start = e.startOfList(list)
	}
	return e.earlier(stay, native.SideNative, start)
}

func (e evidence) earlier(place uint64, side native.Side, start *native.TransferStart) *native.TransferChange {
	newest := e.path.newest()
	change := &native.TransferChange{TransferID: changeOfLog(e.session, place, side), Place: place, Link: newest.Link, At: newest.At, Side: side, Start: start}
	for _, stored := range e.path.Changes {
		if stored.Place == place && stored.Side == side {
			change.TransferID, change.Link, change.At = stored.TransferID, stored.Link, stored.At
		}
	}
	start.At = change.At
	return change
}

func (e evidence) untold(record native.Transfer) []native.TransferLoss {
	if !e.isLost() || record.State != native.TransferOpen || record.To != native.SideLegacy {
		return nil
	}
	return mayMiss(e.path.newest())
}

func isOwing(record native.Transfer, last *ListEntry, now time.Time) bool {
	change := record.Change
	if record.State != native.TransferClosed || change == nil || change.Side != native.SideLegacy || change.Start == nil {
		return false
	}
	back := change.Start.Back
	return lacksEnd(last, change) || back != nil && (back.EndOwed != nil || back.Places != nil && now.Before(back.Places.Until))
}

func lacksEnd(last *ListEntry, change *native.TransferChange) bool {
	return !hasEnded(last) && last.stay() < change.Place
}

func (e evidence) leavesMailOnLegacy() bool {
	getsNative := !isOldPath(e.path.Path) || e.oldPathEnded && e.path.Path == PathNone
	return e.path.newest() == nil && getsNative && (!e.isLost() || e.oldSideHasPlace())
}

func (e evidence) letterMayBeOwed() bool {
	if e.path.newest() != nil || !isOldPath(e.path.Path) {
		return false
	}
	if place := e.old.Place; place != nil {
		return place.Stay > 0 && e.old.Told.Stay != place.Stay
	}
	return errors.Is(e.old.PlaceErr, ErrChanging)
}

func hasEnded(last *ListEntry) bool {
	return last == nil || last.Kind() == listentry.MoveEnd || last.Kind() == listentry.OwnEnd
}
