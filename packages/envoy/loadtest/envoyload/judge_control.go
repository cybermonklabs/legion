package envoyload

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"
)

type controlFault struct {
	shows, beside []*regexp.Regexp
	// knob is the setting of the control's run file that plants the fault. One that is a time is the
	// least that the first of shows reads.
	knob string
}

func shows(patterns ...string) controlFault { return controlFault{shows: patternsOf(patterns)} }

func (f controlFault) and(patterns ...string) controlFault {
	f.beside = patternsOf(patterns)
	return f
}

func (f controlFault) by(knob string) controlFault {
	f.knob = knob
	return f
}

func patternsOf(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile(pattern))
	}
	return out
}

var (
	oneLoadPoint  = shows(`^the run has 1 load points, fewer than 5$`, `^the run has no load point at 10 times$`)
	readsTooWide  = shows(`: its reads span ([6-9]\.[0-9]+)s, more than 5 seconds$`, `: required read span is [6-9]\.[0-9]+s, above 5s`)
	noMemStats    = `runtime\.MemStats" section`
	wrongSysSum   = `memstats: Sys is [0-9]+, but .* is [0-9]+$`
	tenthOfCalls  = `differ by (9\.[5-9][0-9]*|10\.[0-4][0-9]*)%`
	totalsOfCalls = `advisories against [0-9]+ calls of api\.total, beyond [15]%$`
)

var controlFaults = map[string]map[string]controlFault{
	"runs/h-v-drive-1fe4920b.yaml": {
		"drives.failed-requests": shows(`refused request does not name the refusal of its own subject .* context deadline exceeded`),
	},
	"runs/h-v-drive-5cecedcd.yaml": {
		"drives.handback": shows(`naks reached the durable after the standby created it again$`, `standby was delivered [0-9]+ of its messages more than once`,
			`logged no WARN that it severed the connection`),
	},
	"runs/h-v-drive-a5fdab4c.yaml": {
		"drives.first-delivery": shows(`mention_received, at .*, came before its event_received`, `shows no mention_waiting$`),
	},
	"runs/controls/h-v-drive-events-reading-proxy.yaml": {
		"drives.handback": shows(`ran behind the "reading" proxy, not the stalling one$`, `hand-back bytes left the client's own send queue$`, `read no byte in the client's own send queue before the hold was lost$`).
			and(`naks reached the durable after the standby created it again$`, `standby was delivered [0-9]+ of its messages more than once`),
	},
	"runs/controls/h-v-drive-events-unknown.yaml": {
		"drives.event-exists": shows(`names event no_such_drive, which the catalogue lacks`),
	},
	"runs/controls/h-v-job-drop-listener-series.yaml": {
		"job.not-served": shows(`^rule envoy_delivery/envoy_session_without_consumer is not served: .* serves no envoy_sessions_without_consumer$`),
	},
	"runs/controls/h-v-memory-skew.yaml": {
		"memory.points": oneLoadPoint, "memory.window": readsTooWide.by("reads_skew"),
	},
	"runs/controls/memory-late-response.yaml": {
		"memory.points": oneLoadPoint, "memory.window": readsTooWide.by("reads_response_delay"),
	},
	"runs/controls/memory-cut-memstats.yaml": {
		"memory.points":   oneLoadPoint,
		"memory.complete": shows(noMemStats),
		"memory.window":   shows(`: a read never completed, so its reads hold no 5-second window$`, noMemStats),
		"memory.memstats": shows(noMemStats),
	},
	"runs/controls/memory-gcsys.yaml": {
		"memory.points":   oneLoadPoint,
		"memory.complete": shows(wrongSysSum),
		"memory.window":   shows(`: a read never completed, so its reads hold no 5-second window$`, wrongSysSum),
		"memory.memstats": shows(wrongSysSum),
	},
	"runs/controls/h-v-profiles-coupled.yaml": {
		"profiles.axes": shows(`^no phase multiplies [a-z_]+ alone$`),
		"profiles.independent-offer": shows(`^phase live-sessions \(live_sessions ×2\): offered registrations_per_s\[\] .*, beyond 20%$`).
			and(`^phase live-sessions/0 planned [0-9.e+]+ of (registrations_per_s|topics_per_session), and its profile asks for`,
				`^phase live-sessions/0 offered registrations_per_s\[\] .*, beyond 20%$`),
	},
	"runs/controls/audit-busiest-twice.yaml": {
		"audit.step-total": shows(`: api\.total moved ([0-9]+) between its reads, the record says [0-9]+: twice as many$`,
			`: its servers sum to [0-9]+ advisories and [0-9]+ calls, the step says`, totalsOfCalls),
	},
	"runs/controls/audit-close-after-10s.yaml": {
		"audit.whole-total": shows(`advisories against [0-9]+ calls differ by [0-9.]+%, beyond 1%$`, totalsOfCalls),
	},
	"runs/controls/audit-tenth-left-out.yaml": {
		"audit.step-total": shows(tenthOfCalls+`, beyond 5%$`, totalsOfCalls), "audit.whole-total": shows(tenthOfCalls+`, beyond 1%$`, totalsOfCalls),
	},
	"runs/controls/audit-nojs-counted.yaml": {
		"audit.step-total":  shows(tenthOfCalls+`, beyond 5%$`, `tally 0 advisories of the account NOJS apart, which sent [1-9][0-9]*$`, totalsOfCalls),
		"audit.whole-total": shows(tenthOfCalls+`, beyond 1%$`, totalsOfCalls),
	},
	"runs/controls/audit-pending-limit.yaml": {
		"audit.step-volume": shows(` 0 advisories, fewer than 2,?000`),
		"audit.step-total":  shows(` 0 advisories against [0-9]+ calls differ by 100\.00%, beyond 5%$`, totalsOfCalls),
		"audit.whole-total": shows(` 0 advisories against [0-9]+ calls differ by 100\.000%, beyond 1%$`, totalsOfCalls),
		"audit.no-drop":     shows(`the audit connection to nats-[0-2] dropped [1-9][0-9]* messages with [1-9][0-9]* slow-consumer events$`).and(`the audit connection to nats-[0-2] dropped [1-9][0-9]* messages`),
	},
	"runs/controls/audit-skip-readiness.yaml": {
		"audit.readiness": shows(`^server nats-0's /subsz of account [A-Z]+ does not list the audit connection$`, `^the first /varz read came before /subsz of each account listed`).by("audit_skip_readiness"),
	},
}

var faultOfItsOwn = []string{"events.drop", "events.drive-faults", "replay.signature", "job.invalid-build"}

func holdToPlantedFault(faults map[string]controlFault, file string, knobs map[string]any, expected []string, clauses []ClauseVerdict) {
	for i, v := range clauses {
		if v.Status != ClauseFail || !slices.Contains(expected, v.ID) || slices.Contains(faultOfItsOwn, v.ID) || len(v.BlockedBy) > 0 {
			continue
		}
		if why := faults[v.ID].unshown(v.issues, knobs); why != "" {
			clauses[i].Status, clauses[i].Detail = ClauseIncomplete, "it fails, and not by the fault that "+file+" plants: "+why+": "+v.Detail
		}
	}
}

func (f controlFault) unshown(issues []string, knobs map[string]any) string {
	if len(f.shows) == 0 {
		return "the judge knows no fault of that run file for this clause"
	}
	if value, set := knobs[f.knob]; f.knob != "" {
		if !set || value == false {
			return "its run file does not set " + f.knob
		}
		if least, err := time.ParseDuration(fmt.Sprint(value)); err == nil && !slices.ContainsFunc(issues, func(issue string) bool {
			read := f.shows[0].FindStringSubmatch(issue)
			if len(read) < 2 {
				return false
			}
			seconds, err := strconv.ParseFloat(read[1], 64)
			return err == nil && seconds >= least.Seconds()
		}) {
			return fmt.Sprintf("no issue reads the %s that %s sets", least, f.knob)
		}
	}
	for _, pattern := range f.shows {
		if !slices.ContainsFunc(issues, pattern.MatchString) {
			return fmt.Sprintf("no issue reads %q", pattern)
		}
	}
	known := slices.Concat(f.shows, f.beside)
	for _, issue := range issues {
		if !slices.ContainsFunc(known, func(pattern *regexp.Regexp) bool { return pattern.MatchString(issue) }) {
			return "another fault shows: " + issue
		}
	}
	return ""
}
