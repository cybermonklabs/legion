package envoyload

// taps.go is the request tap: the outside record Q of the API cut relations (COUNTERS.md,
// "Outside samples"). It records nothing itself: the one internal/jsapitap core records every
// $JS.API request but the CONSUMER.MSG.NEXT pulls, each with its reply subject, under the inbox
// prefix that subject begins with, and this file reads that record into request observations
// with their program generations (program_lifetimes.go). A request whose reply no registered
// prefix names belongs to the generation whose connection subscribes that inbox in a
// /connz?subs=1&auth=true read, or to none: it is then an error naming the prefix, never a count
// under a generic bucket. A $JS.API.CONSUMER.NAMES page is an ordinary request of its program, as
// every other raw request is.
//
// Order: the harness starts the tap (StartRequestTap) before it starts any measured process.
// jsapitap.New subscribes and flushes before it returns, so no request of a process started later
// can reach the servers before the record does; a process started earlier could send requests the
// record never holds, and its first interval would be incomplete.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/jsapitap"
)

// ErrRequestUnattributed is wrapped by the error of a recorded request that no program
// generation can be given: a reply under no registered prefix, with no generation's connection
// subscribing it, or no reply at all.
var ErrRequestUnattributed = errors.New("a recorded API request belongs to no program generation")

// RequestAttribution is how a request observation got its generation.
type RequestAttribution string

const (
	// AttributedByPrefix is a request whose reply begins with the generation's inbox prefix.
	AttributedByPrefix RequestAttribution = "prefix"
	// AttributedBySubscriber is a request whose reply no prefix names, given the generation of the
	// connection that subscribes that inbox in a /connz read.
	AttributedBySubscriber RequestAttribution = "connz_subscriber"
)

// RequestObservation is one API request the core recorded. Subject and Reply are the request's;
// Family is its operation (ClassifyAPISubject), other for a subject no committed form matches.
// A generation's request has its ProgramGeneration and InstanceID; an observer's has Observer
// alone. Prefix is the registered prefix whose record held it, empty for a request attributed by
// its subscriber, which Subscriber names; Index is its place, from 0, in the core's record of
// Prefix, or of jsapitap.Unattributed when Prefix is empty.
type RequestObservation struct {
	ProgramGeneration
	InstanceID  string
	Observer    string
	Subject     string
	Reply       string
	Family      string
	Prefix      string
	Attribution RequestAttribution
	Subscriber  *ObservedConnection
	Index       int
}

// RequestTapObservation is one reading of the request tap. It keeps every generation and
// observer of the map, those with no request among them, and every connection of the /connz
// reads it was given. Requests are the generations' requests, generation by generation in the
// map's order, each prefix's in the core's order and then those attributed by subscriber;
// ObserverRequests are the harness's own, never a program's.
type RequestTapObservation struct {
	Generations      []ProgramLifetime
	Observers        []HarnessObserverIdentity
	Connections      []ObservedConnection
	Requests         []RequestObservation
	ObserverRequests []RequestObservation
}

// Q is the number of requests of each generation, by instance id, 0 for one with none.
func (o RequestTapObservation) Q() map[string]int {
	q := make(map[string]int, len(o.Generations))
	for _, g := range o.Generations {
		q[g.InstanceID] = 0
	}
	for _, r := range o.Requests {
		q[r.InstanceID]++
	}
	return q
}

// RequestTap is the one jsapitap core of a run, started with every prefix of its lifetime map, on
// conn, whose reconnects when the tap started it keeps.
type RequestTap struct {
	core       *jsapitap.Recorder
	lifetimes  *ProgramLifetimes
	conn       *nats.Conn
	reconnects uint64
}

// StartRequestTap starts the jsapitap core on conn, a harness connection allowed to subscribe to
// $JS.API.> and to publish the core's flush sentinels, with every generation's and observer's
// prefix. Call it before any measured process starts (the order this file's comment gives). The
// caller owns conn and closes it after Close.
func StartRequestTap(conn *nats.Conn, lifetimes *ProgramLifetimes) (*RequestTap, error) {
	reconnects := conn.Stats().Reconnects
	core, err := jsapitap.New(conn, lifetimes.Prefixes()...)
	if err != nil {
		return nil, fmt.Errorf("envoyload: start the request tap: %w", err)
	}
	return &RequestTap{core: core, lifetimes: lifetimes, conn: conn, reconnects: reconnects}, nil
}

// Flush is the core's Flush: on the tap's server, every request that server received before it
// began is recorded when it returns.
func (t *RequestTap) Flush(ctx context.Context) error { return t.core.Flush(ctx) }

// Close stops the core.
func (t *RequestTap) Close() error { return t.core.Close() }

// Observe reads the core's record, with reads for the requests no prefix names.
func (t *RequestTap) Observe(reads []ConnzRead) (RequestTapObservation, error) {
	return ObserveRequests(t.lifetimes, t.core.Requests(), reads)
}

// Counts is the core's count of the requests recorded under each prefix so far, 0 for a prefix
// with none (jsapitap.Recorder.Counts): a sample's Q_lo, read once a Flush returned.
func (t *RequestTap) Counts() map[string]int { return t.core.Counts() }

// Requests is the core's record so far (jsapitap.Recorder.Requests).
func (t *RequestTap) Requests() map[string][]jsapitap.Request { return t.core.Requests() }

// Health is what the tap may have lost by now: its connection's reconnects since it started and
// whether it closed. The core's subscription has no pending limit, so it drops no request.
func (t *RequestTap) Health() TapHealth {
	return TapHealth{Dropped: map[string]int{}, StartReconnects: t.reconnects, Reconnects: t.conn.Stats().Reconnects, Closed: t.conn.IsClosed()}
}

// ObserveRequests reads recorded, the record of a jsapitap core started with lifetimes'
// prefixes (Recorder.Requests), into an observation. Each request recorded under a generation's
// prefix is that generation's, and each under an observer's prefix that observer's. Each request
// under jsapitap.Unattributed is given the generation whose connection subscribes its reply in
// reads (BySubscriber); one no generation can be given is an error naming its reply's prefix and
// wrapping ErrRequestUnattributed. So is a record whose prefixes are not the map's, and a pull,
// which the core never records. Any failure returns no observation.
func ObserveRequests(lifetimes *ProgramLifetimes, recorded map[string][]jsapitap.Request, reads []ConnzRead) (RequestTapObservation, error) {
	obs := RequestTapObservation{Generations: lifetimes.Generations(), Observers: lifetimes.Observers()}
	for _, read := range reads {
		for _, c := range read.Connections {
			obs.Connections = append(obs.Connections, ObservedConnection{ServerID: read.ServerID, ConnzConnection: c})
		}
	}
	var problems []error
	fail := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}
	for _, prefix := range lifetimes.prefixes {
		if _, ok := recorded[prefix]; !ok {
			fail("the core's record has no entry for the registered prefix %q: it was started without it", prefix)
		}
	}
	for key := range recorded {
		if _, ok := lifetimes.owners[key]; !ok && key != jsapitap.Unattributed {
			fail("the core's record has an entry for %q, which is no registered prefix", key)
		}
	}
	byGeneration := make([][]RequestObservation, len(lifetimes.generations))
	observe := func(owner prefixOwner, prefix string, index int, request jsapitap.Request, subscriber *ObservedConnection) {
		family, excluded, err := ClassifyAPISubject(request.Subject)
		switch {
		case errors.Is(err, ErrUnknownAPISubject) && strings.HasPrefix(request.Subject, apiSubjectPrefix):
			family = "other"
		case err != nil:
			fail("the core recorded %q, which is no API request: %v", request.Subject, err)
			return
		case excluded:
			fail("the core recorded the pull %s, which it never records", request.Subject)
			return
		}
		r := RequestObservation{Subject: request.Subject, Reply: request.Reply, Family: family, Prefix: prefix, Index: index, Attribution: AttributedByPrefix}
		if subscriber != nil {
			r.Attribution, r.Subscriber = AttributedBySubscriber, subscriber
		}
		if owner.observer >= 0 {
			r.Observer = lifetimes.observers[owner.observer].Name
			obs.ObserverRequests = append(obs.ObserverRequests, r)
			return
		}
		g := lifetimes.generations[owner.generation]
		r.ProgramGeneration, r.InstanceID = g.ProgramGeneration, g.InstanceID
		byGeneration[owner.generation] = append(byGeneration[owner.generation], r)
	}
	// Generation by generation, then observer by observer, each prefix's record in its order.
	for i := range lifetimes.generations {
		for _, prefix := range lifetimes.generations[i].InboxPrefixes {
			for index, request := range recorded[prefix] {
				observe(prefixOwner{generation: i, observer: -1}, prefix, index, request, nil)
			}
		}
	}
	for i := range lifetimes.observers {
		for _, prefix := range lifetimes.observers[i].InboxPrefixes {
			for index, request := range recorded[prefix] {
				observe(prefixOwner{generation: -1, observer: i}, prefix, index, request, nil)
			}
		}
	}
	// A request no prefix names: its reply's subscriber, once for each reply.
	type resolution struct {
		generation int
		connection ObservedConnection
		err        error
	}
	resolved := map[string]resolution{}
	for index, request := range recorded[jsapitap.Unattributed] {
		if request.Reply == "" {
			problems = append(problems, fmt.Errorf("the request %s, recorded at %d of %s, has no reply subject: %w", request.Subject, index, jsapitap.Unattributed, ErrRequestUnattributed))
			continue
		}
		res, seen := resolved[request.Reply]
		if !seen {
			res.generation, res.connection, res.err = lifetimes.subscriberOf(request.Reply, reads)
			resolved[request.Reply] = res
		}
		if res.err != nil {
			problems = append(problems, fmt.Errorf("the request %s with reply %s, recorded at %d of %s: its reply prefix %q is no registered generation's, and %v: %w", request.Subject, request.Reply, index, jsapitap.Unattributed, replyPrefix(request.Reply), res.err, ErrRequestUnattributed))
			continue
		}
		connection := res.connection
		observe(prefixOwner{generation: res.generation, observer: -1}, "", index, request, &connection)
	}
	if len(problems) > 0 {
		return RequestTapObservation{}, fmt.Errorf("envoyload: the request tap: %w", errors.Join(problems...))
	}
	for _, requests := range byGeneration {
		obs.Requests = append(obs.Requests, requests...)
	}
	return obs, nil
}

// replyPrefix is a reply subject without its last token, the prefix its requester's inbox has:
// the whole subject where it has one token.
func replyPrefix(reply string) string {
	if i := strings.LastIndexByte(reply, '.'); i > 0 {
		return reply[:i]
	}
	return reply
}
