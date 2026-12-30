package linequery_test

import (
	"fmt"
	"strings"
)

func gapRow(l lifetime, first, last int, from, to string) string {
	return fmt.Sprintf(`{"program":%q,"replica":%q,"lifetime_id":%q,"first_missing":%d,"last_missing":%d,"span_start":"%s %s+00","span_end":"%s %s+00"}`,
		l.program, l.replica, l.id, first, last, day, from, day, to)
}

func lineGapsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "a lost line is a gap in its lifetime's sequence, which runs through every kind of line and the marks",
			in: window(
				l.delivery(1, "10:01:00", 1, "issue", "session", "session-a", "received"),
				l.webhook(2, "10:02:00", "github", "push", "", "1234", "stored", 700, ""),
				l.mark(3, "10:03:00", "roles_held", 1),
				l.roleSend(5, "10:05:00", "publish", "reviewer", "session", "session-a"),
				l.mark(6, "10:06:00", "roles_held", 1),
				l.sessionStart(9, "10:09:00", "session-a"),
				l.record(1, "10:04:00", "process"),
				listenerB.deregistration(1, "10:01:00", "deleted", "session", false),
				listenerB.mark(2, "10:02:00", "roles_held", 1),
				listenerB.apiError(3, "10:03:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
				dispatchA.durableAck(1, "10:01:00", "delivery-events", 1, "issue", "ack"),
				dispatchA.outbox(3, "10:03:00", "event-1", "reviewer"),
			),
			want: []string{
				gapRow(dispatchA, 2, 2, "10:01:00", "10:03:00"),
				gapRow(l, 4, 4, "10:03:00", "10:05:00"),
				gapRow(l, 7, 8, "10:06:00", "10:09:00"),
			},
			controls: []control{{"leave the marks out of the sequence", []edit{{"        'envoy.mark',\n", ""}}}, topLevel},
		},
		{
			name: "a gap whose kept neighbours lie on both sides of a window bound is named, and one wholly outside the window is not",
			in: window(
				l.sessionStart(10, "09:56:00", "session-a"),
				l.mark(12, "09:58:00", "roles_held", 1),
				l.sessionStart(13, "09:59:00", "session-a"),
				l.sessionStart(15, "10:02:00", "session-a"),
				l.mark(16, "10:10:00", "roles_held", 1),
				l.sessionStart(17, "10:20:00", "session-a"),
				l.mark(18, "10:30:00", "roles_held", 1),
				l.sessionStart(19, "10:40:00", "session-a"),
				l.sessionStart(20, "10:58:00", "session-a"),
				l.mark(22, "11:01:00", "roles_held", 1),
				l.sessionStart(23, "11:02:00", "session-a"),
				l.sessionStart(25, "11:04:00", "session-a"),
			),
			want: []string{
				gapRow(l, 14, 14, "10:00:00", "10:02:00"),
				gapRow(l, 21, 21, "10:58:00", "11:00:00"),
			},
			controls: []control{
				{"look for gaps only between kept lines inside the window", []edit{{
					"FROM entries\n    WHERE payload->>'event' IN (",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' IN (",
				}}},
				{"ignore the window's bounds", []edit{{"lost_from < window_end AND lost_to >= window_start", "true"}}},
			},
		},
		{
			name: "a gap whose later kept neighbour carries the earlier time, as a line numbered after another can be written before it, spans the two times in order",
			in: window(
				l.sessionStart(30, "10:20:05", "session-a"),
				l.sessionStart(32, "10:20:04", "session-a"),
			),
			want: []string{gapRow(l, 31, 31, "10:20:04", "10:20:05")},
			controls: []control{
				{"take the neighbours' times in line order", []edit{
					{"least(written_at, next_written_at) AS lost_from", "written_at AS lost_from"},
					{"greatest(written_at, next_written_at) AS lost_to", "next_written_at AS lost_to"},
				}},
				{"take the neighbours' times in line order and name only a span longer than an instant", []edit{
					{"least(written_at, next_written_at) AS lost_from", "written_at AS lost_from"},
					{"greatest(written_at, next_written_at) AS lost_to", "next_written_at AS lost_to"},
					{"lost_from < window_end AND lost_to >= window_start", "greatest(lost_from, window_start) < least(lost_to, window_end)"},
				}},
			},
		},
		{
			name: "a gap whose kept neighbours carry one time is named at that time where it lies in the window, the window's start included and its end not",
			in: window(
				l.sessionStart(1, "10:00:00", "session-a"),
				l.sessionStart(3, "10:00:00", "session-a"),
				l.sessionStart(4, "10:30:00", "session-a"),
				l.sessionStart(6, "10:30:00", "session-a"),
				l.sessionStart(7, "11:00:00", "session-a"),
				l.sessionStart(9, "11:00:00", "session-a"),
			),
			want: []string{
				gapRow(l, 2, 2, "10:00:00", "10:00:00"),
				gapRow(l, 5, 5, "10:30:00", "10:30:00"),
			},
			controls: []control{
				{"name only a span longer than an instant", []edit{
					{"lost_from < window_end AND lost_to >= window_start", "greatest(lost_from, window_start) < least(lost_to, window_end)"},
				}},
				{"take the window's end into it", []edit{{"lost_from < window_end", "lost_from <= window_end"}}},
				{"leave the window's start out of it", []edit{{"lost_to >= window_start", "lost_to > window_start"}}},
			},
		},
		rare(window(
			l.delivery(1, "10:01:00", 1, "issue", "session", "session-a", "received"),
			l.expired(3, "10:30:00", "session-b", 3),
			l.delivery(4, "10:31:00", 2, "issue", "session", "session-a", "received"),
		), gapRow(l, 2, 2, "10:01:00", "10:30:00")),
	}
}

func spanRow(kind string, l lifetime, from, to string) string {
	return fmt.Sprintf(`{"kind":%q,"replica":%q,"lifetime_id":%q,"first_missing":null,"last_missing":null,"span_start":"%s %s+00","span_end":"%s %s+00"}`,
		kind, l.replica, l.id, day, from, day, to)
}

func recordGapRow(l lifetime, first, last int, from, to string) string {
	return fmt.Sprintf(`{"kind":"gap","replica":%q,"lifetime_id":%q,"first_missing":%d,"last_missing":%d,"span_start":"%s %s+00","span_end":"%s %s+00"}`,
		l.replica, l.id, first, last, day, from, day, to)
}

var (
	tailAtStop             = control{"end each tail at its stopping record", []edit{{"s.stopped_at + INTERVAL 60 SECOND", "s.stopped_at"}}}
	tailAtWindowEnd        = control{"end a tail at the window's end alone", []edit{{"coalesce(n.next_start, window_end)", "window_end"}}}
	tailAtNextStartRounded = control{"end a tail at the next start as the records round it", []edit{{"min(n.lifetime_start) + INTERVAL 1 SECOND", "min(n.lifetime_start)"}}}
	tailAtEveryStop        = control{"start a tail at every stopping record",
		[]edit{{"shutdown_completed AND (NOT serves_relay_sockets OR relay_sockets_open = 0)", "false"}}}
	noTailAtFailedShutdown = control{"start no tail at a stopping record whose Shutdown failed", []edit{{
		"shutdown_completed AND (NOT serves_relay_sockets OR relay_sockets_open = 0)", "(NOT serves_relay_sockets OR relay_sockets_open = 0)",
	}}}
	neighboursInRecordOrder = control{"take the neighbours' times in record order", []edit{
		{"least(written_at, next_written_at) AS span_start", "written_at AS span_start"},
		{"greatest(written_at, next_written_at) AS span_end", "next_written_at AS span_end"},
	}}
	gapOfOneLost        = control{"take no gap where a single record was lost", []edit{{"WHERE next_seq > record_seq + 1", "WHERE next_seq > record_seq + 2"}}}
	gapAtEveryNeighbour = control{"take a gap between every two kept neighbours", []edit{{"WHERE next_seq > record_seq + 1", "WHERE next_seq > record_seq"}}}
)

func recordGapsTailsCases() []queryCase {
	listener := func(replica, id, start string) lifetime {
		return lifetime{"listener", replica, strings.Repeat(id, 16), at(start)}
	}
	l1, l2, l3, l4, l5 := listener("listener-1", "a1", "09:50:00"), listener("listener-2", "a2", "09:30:00"),
		listener("listener-3", "a3", "10:10:00"), listener("listener-4", "a4", "11:02:00"), listener("listener-5", "a5", "09:00:00")
	l6, l7, l7next := listener("listener-6", "b6", "09:00:00"), listener("listener-7", "b7", "09:00:00"), listener("listener-7", "c7", "10:45:20")
	l8, l9 := listener("listener-8", "b8", "09:00:00"), listener("listener-9", "b9", "09:00:00")
	l10, l10next := listener("listener-10", "d1", "09:00:00"), listener("listener-10", "d2", "10:20:00")
	l11 := listener("listener-11", "e1", "09:00:00")
	l12, l13 := listener("listener-12", "f2", "09:00:00"), listener("listener-13", "f3", "09:00:00")
	l14, l15 := listener("listener-14", "f4", "09:00:00"), listener("listener-15", "f5", "09:00:00")
	l16, l16next := listener("listener-16", "f6", "09:00:00"), listener("listener-16", "f7", "10:20:00")
	return []queryCase{
		{
			name: "a lost record is a gap, and a lifetime's start with none of it kept before the window is unproven from the later of the window's start and its own",
			in: window(
				l1.record(10, "09:56:00", "process"),
				l1.registration(11, "09:58:00", 200, "session-a", 1, false),
				l1.record(13, "10:20:00", "process"),
				l1.sessionStart(1, "10:30:00", "session-a"),
				l1.record(14, "10:59:00", "process"),
				l1.record(15, "11:01:00", "process"),
				l2.record(40, "10:05:00", "process"),
				l2.record(41, "10:30:00", "process"),
				l2.record(42, "11:02:00", "process"),
				l3.record(2, "10:11:00", "process"),
				l3.record(3, "10:40:00", "process"),
				l3.record(4, "11:03:00", "process"),
				l4.record(2, "11:03:00", "process"),
				l5.record(100, "09:58:00", "process"),
				l5.record(101, "10:30:00", "process"),
			),
			want: []string{
				recordGapRow(l1, 12, 12, "10:00:00", "10:20:00"),
				spanRow("unproven_start", l2, "10:00:00", "10:05:00"),
				spanRow("unproven_start", l3, "10:10:00", "10:11:00"),
				spanRow("unproven_tail", l5, "10:30:00", "11:00:00"),
			},
			controls: []control{
				{"drop the entries after the window before reading gaps and tails", []edit{{
					"FROM entries\n    WHERE payload->>'msg' = 'envoy census record'",
					"FROM entries, window_bounds\n    WHERE written_at < window_end AND payload->>'msg' = 'envoy census record'",
				}}},
				{"drop the entries before the window before reading gaps and tails", []edit{{
					"FROM entries\n    WHERE payload->>'msg' = 'envoy census record'",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND payload->>'msg' = 'envoy census record'",
				}}},
				{"start each unproven span at the window's start alone", []edit{{"greatest(window_start, lifetime_start)", "window_start"}}},
				{"take a lifetime's first kept record in the window as its start", []edit{{"greatest(window_start, lifetime_start)", "first_kept_at"}}},
				topLevel,
				gapOfOneLost,
				gapAtEveryNeighbour,
			},
		},
		{
			name: "a stopping record starts a tail of 60 seconds, or to the replica's next lifetime, unless Shutdown completed with no relay socket open",
			in: window(
				l6.record(18, "09:59:00", "process"),
				l6.record(19, "10:39:00", "process"),
				l6.stopping(20, "10:40:00", true, true, 1),
				l6.record(21, "10:40:05", "relay_socket_closed", "pairing", 1, "session_id", "session-a", "ended_by", "listener", "code", 1001, "reason", "stopping"),
				l7.record(28, "09:59:00", "process"),
				l7.record(29, "10:44:00", "process"),
				l7.stopping(30, "10:45:00", false, false, 0),
				l7next.record(1, "10:45:21", "process"),
				l7next.record(2, "11:02:00", "process"),
				l8.record(48, "09:59:00", "process"),
				l8.record(49, "10:49:00", "process"),
				l8.stopping(50, "10:50:00", true, false, 0),
				l9.record(58, "09:59:00", "process"),
				l9.record(59, "10:54:00", "process"),
				l9.stopping(60, "10:55:00", true, true, 0),
			),
			want: []string{
				spanRow("unproven_tail", l6, "10:40:00", "10:41:00"),
				spanRow("unproven_tail", l7, "10:45:00", "10:45:21"),
			},
			controls: []control{tailAtEveryStop, noTailAtFailedShutdown, tailAtStop},
		},
		{
			name: "a lifetime with no kept stopping record is unproven from its last kept record to the start of its replica's next lifetime, or the window's end",
			in: window(
				l10.record(4, "09:59:30", "process"),
				l10.record(5, "10:00:30", "process"),
				l10next.record(1, "10:20:01", "process"),
				l10next.record(2, "11:01:00", "process"),
			),
			want:     []string{spanRow("unproven_tail", l10, "10:00:30", "10:20:01")},
			controls: []control{tailAtWindowEnd},
		},
		{
			name: "a tail that starts after its replica's next start in whole seconds is named to one second after that start",
			in: window(
				l16.record(4, "09:59:30", "process"),
				l16.record(5, "10:20:00.2", "process"),
				l16next.record(1, "10:20:00.8", "process"),
				l16next.record(2, "11:01:00", "process"),
			),
			want:     []string{spanRow("unproven_tail", l16, "10:20:00.2", "10:20:01")},
			controls: []control{tailAtNextStartRounded},
		},
		{
			name: "a gap whose later kept neighbour carries the earlier time, as a record numbered after another can be written before it, spans the two times in order",
			in: window(
				l12.record(4, "09:59:00", "process"),
				l12.record(5, "10:20:05", "process"),
				l12.record(7, "10:20:04", "process"),
				l12.record(8, "11:01:00", "process"),
			),
			want:     []string{recordGapRow(l12, 6, 6, "10:20:04", "10:20:05")},
			controls: []control{neighboursInRecordOrder},
		},
		{
			name: "a gap whose kept neighbours carry one time is named at that time where it lies in the window, the window's start included and its end not",
			in: window(
				l13.record(4, "09:59:00", "process"),
				l13.record(5, "10:30:00", "process"),
				l13.record(7, "10:30:00", "process"),
				l13.record(8, "11:01:00", "process"),
				l14.record(1, "09:59:00", "process"),
				l14.record(2, "10:00:00", "process"),
				l14.record(4, "10:00:00", "process"),
				l14.record(5, "11:01:00", "process"),
				l15.record(1, "09:59:00", "process"),
				l15.record(2, "11:00:00", "process"),
				l15.record(4, "11:00:00", "process"),
				l15.record(5, "11:01:00", "process"),
			),
			want: []string{
				recordGapRow(l13, 6, 6, "10:30:00", "10:30:00"),
				recordGapRow(l14, 3, 3, "10:00:00", "10:00:00"),
			},
			controls: []control{
				{"name only a span longer than an instant", []edit{{"spans.span_start <= spans.span_end", "spans.span_start < spans.span_end"}}},
				{"take the window's end into it", []edit{{"spans.span_start < window_end", "spans.span_start <= window_end"}}},
				{"leave the window's start out of it", []edit{{"spans.span_end >= window_start", "spans.span_end > window_start"}}},
			},
		},
		rare(window(
			l11.record(1, "09:59:00", "process"),
			l11.stopping(2, "10:30:00", false, false, 0),
		), spanRow("unproven_tail", l11, "10:30:00", "10:31:00")),
	}
}
