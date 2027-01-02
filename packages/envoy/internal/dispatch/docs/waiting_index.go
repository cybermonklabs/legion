package docs

import (
	"cmp"
	"slices"

	"github.com/reearth/ygo/crdt"
)

type waitingIndex struct {
	list     []*waitingMessage
	arrivals int
	places   map[*waitingMessage]int
	of       map[crdt.ClientID][]*waitingMessage
}

func (i *waitingIndex) reads(list []*waitingMessage) bool {
	return i != nil && len(i.list) == len(list) && (len(list) == 0 || &i.list[0] == &list[0])
}

func (i *waitingIndex) add(message *waitingMessage) {
	i.places[message] = i.arrivals
	i.arrivals++
	for _, span := range message.ranges {
		if of := i.of[span.client]; len(of) == 0 || of[len(of)-1] != message {
			i.of[span.client] = append(of, message)
		}
	}
}

func (i *waitingIndex) inArrivalOrder(a, b *waitingMessage) int {
	return cmp.Compare(i.places[a], i.places[b])
}

func (a *messageAccounting) index() *waitingIndex {
	if !a.indexed.reads(a.waiting) {
		a.indexed = &waitingIndex{places: make(map[*waitingMessage]int, len(a.waiting)), of: make(map[crdt.ClientID][]*waitingMessage, len(a.waiting))}
		for _, message := range a.waiting {
			a.indexed.add(message)
		}
		a.indexed.list = a.waiting
	}
	return a.indexed
}

func (a *messageAccounting) add(message *waitingMessage) {
	indexed := a.indexed.reads(a.waiting)
	a.waiting = append(a.waiting, message)
	if !indexed {
		a.indexed = nil
		return
	}
	a.indexed.add(message)
	a.indexed.list = a.waiting
}

func (a *messageAccounting) remove(gone []*waitingMessage) {
	if len(gone) == 0 {
		return
	}
	index := a.index()
	places := make([]int, 0, len(gone))
	for _, message := range gone {
		if at, waits := slices.BinarySearchFunc(a.waiting, message, index.inArrivalOrder); waits && a.waiting[at] == message {
			places = append(places, at)
		}
	}
	for _, message := range gone {
		delete(index.places, message)
	}
	slices.Sort(places)
	if a.waiting = withoutPlaces(a.waiting, places); len(a.waiting) == 0 {
		a.waiting, a.indexed = nil, nil
		return
	}
	index.list = a.waiting
}

func withoutPlaces(list []*waitingMessage, places []int) []*waitingMessage {
	switch {
	case len(places) == 0:
		return list
	case len(places) == 1 && places[0] < len(list)/2:
		copy(list[1:places[0]+1], list)
		list[0] = nil
		return list[1:]
	}
	kept := list[:places[0]]
	for index, place := range places {
		next := len(list)
		if index+1 < len(places) {
			next = places[index+1]
		}
		kept = append(kept, list[place+1:next]...)
	}
	clear(list[len(kept):])
	return kept
}

func (a *messageAccounting) of(client crdt.ClientID) []*waitingMessage {
	index := a.index()
	of := slices.DeleteFunc(index.of[client], func(message *waitingMessage) bool {
		_, waits := index.places[message]
		return !waits
	})
	if index.of[client] = of; len(of) == 0 {
		delete(index.of, client)
	}
	return of
}

func (a *messageAccounting) ofAny(clients map[crdt.ClientID]uint64) []*waitingMessage {
	var found []*waitingMessage
	for client := range clients {
		found = append(found, a.of(client)...)
	}
	slices.SortFunc(found, a.index().inArrivalOrder)
	return slices.Compact(found)
}
