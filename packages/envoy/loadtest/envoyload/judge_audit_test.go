package envoyload

import (
	"fmt"
	"maps"
	"testing"
	"time"
)

func madeHold() *madeCase {
	c := madeAuditOf("runs/controls/audit-hold-3s.yaml")
	calls := c.audit.Steps[0].Servers[1].Advisories
	c.audit.Holds = []AuditHoldRecord{{Server: jobServers[1], Advisories: calls * int64(len(c.audit.Steps)), Held: calls * int64(len(c.audit.Steps)), ShortestS: 3, LongestS: 3.001}}
	return c
}

func madeNoJS() *madeCase {
	c := madeAuditOf("runs/controls/audit-nojs-apart.yaml")
	step := &c.audit.Steps[0]
	share := 0.1
	requests := int(share * float64(step.APITotalDelta))
	step.Tally.NoJetStreamAccounts[AccountNOJS] = int64(requests)
	c.audit.Subjects = *c.put(auditSubjectsObject, workloadRaw(map[string]int64{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS": step.Advisories, noJSRequestSubject: int64(requests)}))
	p := &c.phases[0]
	at := p.StartedAt.Add(2 * time.Minute)
	c.events[noJSRequestsEvent] = c.event(p, at, jobj{"requests": requests, "advisories": requests, "rate_per_s": float64(requests) / 100, "share": share, "ended_at": at.Add(100 * time.Second), "params": jobj{"share": share},
		"evidence": []EventEvidence{{Kind: noJSRequestsEvent, At: at.Add(10 * time.Second), Detail: string(workloadRaw(noJSDetailOf(requests, requests, uint64(step.APITotalDelta))))}}})
	return c
}

func TestTheAuditsHoldsAndForeignRequestsAreWhatItsRunShows(t *testing.T) {
	t.Parallel()
	hold := func(m jobj) jobj { return first(m["audit"].(jobj)["holds"]) }
	sent := func(m jobj) jobj { return first(m["events"].(jobj)[noJSRequestsEvent]) }
	for name, check := range map[string]struct {
		make func() *madeCase
		rows []evidenceRow
	}{
		"holds": {madeHold, []evidenceRow{
			{"as made", "", "", func(jobj) {}},
			{"an advisory held for a minute", "whole", "for 3s to 60s", func(m jobj) { hold(m)["longest_s"] = 60 }},
			{"half of the advisories", "whole", "held 1500 of 2000", func(m jobj) { hold(m)["held"] = 1500 }},
			{"a drain that held some past its last read", "whole", "and held 7 past its last read", func(m jobj) {
				for _, d := range m["audit"].(jobj)["drain"].([]any) {
					if d := d.(jobj); d["server"] == hold(m)["server"] {
						d["held_advisories"] = 7
					}
				}
			}},
			{"twice the advisories that its server sent", "whole", "held 4000 of 4000 advisories", func(m jobj) { hold(m)["held"], hold(m)["advisories"] = 4000, 4000 }},
		}},
		"no hold": {madeAudit, []evidenceRow{
			{"held advisories in a drain alone", "whole", "and the audit records no hold of it", func(m jobj) { first(m["audit"].(jobj)["drain"])["held_advisories"] = 7 }},
			{"a hold of a harness that no patch changed", "whole", "and its run file patches no harness", func(m jobj) {
				m["audit"].(jobj)["holds"] = []any{AuditHoldRecord{Server: jobServers[1], Advisories: 1000, Held: 1000, ShortestS: 3, LongestS: 3}}
			}},
			{"other pending limits than the run file's", "whole", "and its run file asks for", func(m jobj) {
				first(m["audit"].(jobj)["connections"])["pending_limits"].(jobj)["msgs"] = 1
			}},
			{"dropped messages that no step names", "whole", "dropped 7 messages with 1 slow-consumer errors, and its steps say 0 and 0", func(m jobj) {
				c := first(m["audit"].(jobj)["connections"])
				c["dropped"], c["slow_consumer_events"] = 7, 1
				m["audit"].(jobj)["failures"] = []any{madeJSON[AuditConnectionRecord](c).dropFailure()}
			}},
			{"dropped messages that the audit's failures leave out", "whole", "the audit's failures say that [], and its connections", func(m jobj) {
				c := first(m["audit"].(jobj)["connections"])
				c["dropped"], c["slow_consumer_events"] = 7, 1
				first(m["audit"].(jobj)["steps"])["failures"] = []any{FailureRecord{Kind: auditFailDropped, Detail: fmt.Sprintf("the audit connection to %s dropped 7 messages between a and b: nats: slow consumer, messages dropped", c["server"])}}
			}},
			{"a failure of a total that is right", "whole", "fails its totals by [{audit-total too far", func(m jobj) {
				first(m["audit"].(jobj)["steps"])["failures"] = []any{FailureRecord{Kind: auditFailTotal, Detail: "too far"}}
			}},
			{"other counts by API subject", "whole", "advisories by API subject, and its record says", func(m jobj) {
				rewriteObject(m, m["audit"].(jobj)["subjects"].(jobj), map[string]int64{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS": 1})
			}},
		}},
		"no JetStream": {madeNoJS, []evidenceRow{
			{"as made", "", "", func(jobj) {}},
			{"twice the rate", "whole", "at 6 a second, and ran for 100s", func(m jobj) { sent(m)["rate_per_s"] = 6 }},
			{"another share than the run file's", "whole", "share is 0.2, and what the run stored of it shows 0.1", func(m jobj) { sent(m)["share"] = 0.2 }},
			{"a minute late", "whole", "start is at", func(m jobj) { sent(m)["started_at"] = auditControlT0.Add(time.Hour) }},
			{"requests that brought no advisory", "whole", "advisories is 0, and what the run stored of it shows 300", func(m jobj) { sent(m)["advisories"] = 0 }},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := once(check.make)
			for _, row := range check.rows {
				t.Run(row.name, func(t *testing.T) {
					m := base()
					row.change(m)
					judgeEvidence(t, "h-v-api-audit", m, JudgeOptions{}, row)
				})
			}
		})
	}
}

func rewriteObject(m jobj, ref jobj, value any) {
	data := workloadRaw(value)
	store := maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
	store[ref["object"].(string)] = data
	ref["bytes"], ref["sha256"], m[judgeTestStoreKey] = len(data), sha256Hex(data), store
}
