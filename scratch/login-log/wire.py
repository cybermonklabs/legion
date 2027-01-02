import sys
root = sys.argv[1] + "/packages/envoy/"
def edit(path, *pairs):
    p = root + path
    s = open(p).read()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    open(p, "w").write(s)
N = "internal/cipher/natscallout/"
edit(N + "callout.go",
("""	maxWaiting, maxRefusing, slots, commits int
	holdDelivery """, """	maxWaiting, maxRefusing, slots, commits int
	maxLinesLetIn, maxLinesRefused          int
	holdDelivery """),
("""slots: concurrentDecisions, commits: maxCommitting,
	}""", """slots: concurrentDecisions, commits: maxCommitting,
		maxLinesLetIn: maxLinesLetIn, maxLinesRefused: maxLinesRefused,
	}"""),
("sessions: &refusedSessions{clock: clk}},\n", "sessions: &refusedSessions{clock: clk},\n\t\t\trelease: buildversion.ConnectionBuild(), decisions: newDecisionLog(rs.maxLinesLetIn, rs.maxLinesRefused)},\n"),
("""	"github.com/sjawhar/envoy/internal/bus"
""", """	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
"""),
("""	hub                         *hubClock
}""", """	hub                         *hubClock
	release                     string
	decisions                   *decisionLog
}"""),
("""	a.send(msg, req, user, refused, serverXKey)
	answered := a.clock.Now()
	a.deps.Metrics.record(kind, refused, answered.Sub(received.at))
""", """	sent := a.send(msg, req, user, refused, serverXKey)
	answered := a.clock.Now()
	a.deps.Metrics.record(kind, refused, answered.Sub(received.at))
	if a.deps.Program != "" {
		said := refused
		if !sent {
			said = refuse(labelNotSent, "")
		}
		a.decisions.add(a.line(req, user, decision, said, received, answered))
	}
"""),
("refused *Refusal, serverXKey string) {\n", "refused *Refusal, serverXKey string) bool {\n"),
("""could not be encoded for " + req.Host + ": " + err.Error() })
		return
""", """could not be encoded for " + req.Host + ": " + err.Error() })
		return false
"""),
("""could not be sealed to the server's key: " + err.Error() })
			return
""", """could not be sealed to the server's key: " + err.Error() })
			return false
"""),
("""could not be sent to " + req.Host + ": " + err.Error() })
	}
}
""", """could not be sent to " + req.Host + ": " + err.Error() })
		return false
	}
	return true
}
"""),
("""func loginEnd(issued, received time.Time, decision Decision, draw func() float64) (time.Time, bool) {
	left := min(userLife, decision.Expires.Sub(received))
	if issued.IsZero() {
		if left <= unnamedTimeReserve {
			return time.Time{}, false
		}
		issued, left = received.Truncate(time.Second), left-unnamedTimeReserve
	}
	if decision.EndUnread {
		left = min(left, unreadEndLife)
	}
""", """func loginEnd(issued, received time.Time, decision Decision, draw func() float64) (time.Time, bool) {
	left := longestLeft(issued, received, decision)
	if issued.IsZero() {
		issued = received.Truncate(time.Second)
	}
"""),
("""func issued(protected *natsgrant""", """func longestLeft(issued, received time.Time, decision Decision) time.Duration {
	left := min(userLife, decision.Expires.Sub(received))
	if issued.IsZero() {
		if left <= unnamedTimeReserve {
			return 0
		}
		left -= unnamedTimeReserve
	}
	if decision.EndUnread {
		left = min(left, unreadEndLife)
	}
	return left
}

func issued(protected *natsgrant"""),
("""// ended lasts unreadEndLife at most. draw takes a part of what is left then, and is nil for a login
// that gets all of it.
""", """// ended lasts unreadEndLife at most. draw takes a part of what is left then (longestLeft), and is nil
// for a login that gets all of it.
"""),
)
edit(N + "report.go", ("""cannot be read", countFields(counts, first)...)
	}
}""", """cannot be read", countFields(counts, first)...)
	}
	s.answer.reportDecisions()
}"""))
edit(N + "stored_path.go", ("""pathGrant(deps, valid, admission, decision.Account, decision.Grant); err != nil {
			return Decision{}, err
		}
""", """pathGrant(deps, valid, admission, decision.Account, decision.Grant); err != nil {
			return Decision{}, err
		}
		decision.Path = admission.Path
"""))
edit(N + "decide.go",
("""		decision.Labels, _ = deps.labelsWhereRead(records...)
""", """		labels, keyUnread := deps.labelsWhereRead(records...)
		decision.Labels, decision.LabelsUnread = labels, keyUnread != ""
"""),
("""	EndUnread bool
}
""", """	EndUnread bool
	// LabelsUnread is whether the user is let in without labels because their key could not be read.
	LabelsUnread bool
	// Path is the stored path of a session, and "" for every other user.
	Path sessionpath.Path
}
"""),
("""	// NeedsLayout is set for the new servers,""", """	// Program is who decides, as each decision's line in the log names it (signinlog.Line), and Hub the servers
	// that it answers. Without Program no decision gets a line.
	Program, Hub string
	// NeedsLayout is set for the new servers,"""),
)
edit("cmd/cipherd/main.go", ("""			ClickHouseIssuer:    cfg.NATS.ClickHouseIssuer,
		}""", """			ClickHouseIssuer:    cfg.NATS.ClickHouseIssuer,
			Program:             "cipher",
		}"""))
edit("cmd/cipherd/nats_sets.go", ("""	deps.Log, deps.Metrics = deps.Log.With("hub", "native"), deps.Metrics.On("native")
""", """	deps.Log, deps.Metrics, deps.Hub = deps.Log.With("hub", "native"), deps.Metrics.On("native"), "native"
"""))
