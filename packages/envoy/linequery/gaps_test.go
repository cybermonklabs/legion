package linequery_test

import "fmt"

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
				l.durableAck(1, "10:01:00", "listener-ci-repairs", 1, "issue", "ack"),
				l.webhook(2, "10:02:00", "github", "push", "", "1234", "stored", 700, ""),
				l.mark(3, "10:03:00"),
				l.roleSend(5, "10:05:00", "publish", "reviewer", "session", "session-a"),
				l.mark(6, "10:06:00"),
				l.apiError(9, "10:09:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
				listenerB.durableAck(1, "10:01:00", "listener-ci-repairs", 2, "issue", "ack"),
				listenerB.mark(2, "10:02:00"),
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
				l.roleSend(10, "09:56:00", "publish", "reviewer", "session", "session-a"),
				l.mark(12, "09:58:00"),
				l.roleSend(13, "09:59:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(15, "10:02:00", "publish", "reviewer", "session", "session-a"),
				l.mark(16, "10:10:00"),
				l.roleSend(17, "10:20:00", "publish", "reviewer", "session", "session-a"),
				l.mark(18, "10:30:00"),
				l.roleSend(19, "10:40:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(20, "10:58:00", "publish", "reviewer", "session", "session-a"),
				l.mark(22, "11:01:00"),
				l.roleSend(23, "11:02:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(25, "11:04:00", "publish", "reviewer", "session", "session-a"),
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
				l.roleSend(30, "10:20:05", "publish", "reviewer", "session", "session-a"),
				l.roleSend(32, "10:20:04", "publish", "reviewer", "session", "session-a"),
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
				l.roleSend(1, "10:00:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(3, "10:00:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(4, "10:30:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(6, "10:30:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(7, "11:00:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(9, "11:00:00", "publish", "reviewer", "session", "session-a"),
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
			l.durableAck(1, "10:01:00", "listener-ci-repairs", 1, "issue", "ack"),
			l.durableAck(3, "10:30:00", "listener-ci-repairs", 2, "issue", "ack"),
			l.durableAck(4, "10:31:00", "listener-ci-repairs", 3, "issue", "ack"),
		), gapRow(l, 2, 2, "10:01:00", "10:30:00")),
	}
}
