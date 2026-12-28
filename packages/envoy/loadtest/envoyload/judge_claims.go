package envoyload

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type sessionRole struct{ session, role string }

type handBack struct {
	from, until time.Time
	called      bool
	answered    *bool
}

func (h handBack) shows(c RoleClaim) bool {
	return !c.AskedAt.Before(h.from) && !c.AskedAt.After(h.until) && (h.answered == nil || *h.answered == (c.AnsweredAt != nil)) &&
		(c.AnsweredAt == nil || !h.called || !c.AnsweredAt.After(h.until))
}

func (v *judgeView) handBacks(rows eventRows) (map[sessionRole][]handBack, error) {
	shown := map[sessionRole][]handBack{}
	for _, p := range v.phases {
		stops := readRows[StopTranscript](p.cache, "stops", p.Stops)
		if stops.err != nil {
			return nil, stops.err
		}
		for _, s := range stops.rows {
			for _, back := range s.RoleHandBacks {
				// The stop reads its clock for the call just after it began to time it.
				began := back.AnsweredAt.Add(-time.Duration(back.TookMS*float64(time.Millisecond)) - time.Millisecond)
				if began.Before(s.StartedAt) {
					began = s.StartedAt
				}
				key := sessionRole{s.SessionID, back.Role}
				shown[key] = append(shown[key], handBack{began, back.AnsweredAt, true, new(back.Status == http.StatusOK)})
			}
		}
	}
	for _, r := range rows.released {
		key, one := sessionRole{r.Holder, r.Role}, handBack{from: r.Before.AnsweredAt, until: r.Before.AnsweredAt}
		if r.SentAt != nil {
			one = handBack{from: *r.SentAt, until: *r.SentAt, called: true}
		}
		if r.SentAt != nil && r.AnsweredAt != nil {
			one.until = *r.AnsweredAt
		}
		// A release that did not end may have had its answer or not.
		if r.SentAt != nil && r.Complete {
			one.answered = new(true)
		}
		shown[key] = append(shown[key], one)
	}
	return shown, nil
}

func (v *judgeView) claimIssues(rows eventRows) []string {
	var issues issueList
	if v.changes == nil {
		return issues
	}
	shown, err := v.handBacks(rows)
	if err != nil {
		issues.addf("the stops do not read: %v", err)
		return issues
	}
	quiet, wrong, followed, claimed := v.quiet(), sessionFaults{}, map[sessionRole]time.Time{}, map[sessionRole]bool{}
	for _, c := range v.changes.Follows {
		for _, topic := range c.Topics {
			if role, named := strings.CutPrefix(topic, contracts.RoleTopicPrefix); named && c.Change == ChangeFollow {
				followed[sessionRole{c.SessionID, role}] = c.AskedAt
			}
		}
	}
	asked, answers := map[RoleClaim]bool{}, lastAnswers{}
	for _, c := range v.changes.Claims {
		wrong.note(answers.late(c.SessionID+" "+c.Role, c.AskedAt, c.AnsweredAt), "calls for a role whose answer came after the next of their session was asked for, or too late for a call", c.SessionID, c.AskedAt)
		key, call := sessionRole{c.SessionID, c.Role}, RoleClaim{Role: c.Role, SessionID: c.SessionID, AskedAt: c.AskedAt}
		wrong.note(asked[call], "calls for a role that stand in it twice", c.SessionID, c.AskedAt)
		asked[call] = true
		wrong.note(c.AskedAt.Before(v.rec.Attempt.StartedAt) || c.AskedAt.After(v.rec.Attempt.EndedAt) || c.AnsweredAt != nil && (c.AnsweredAt.Before(c.AskedAt) || c.AnsweredAt.After(v.rec.Attempt.EndedAt)),
			"calls for a role at no time of the attempt", c.SessionID, c.AskedAt)
		if c.Change == ChangeClaim {
			_, follows := followed[key]
			wrong.note(quiet && !follows, "claims of a role that their session never followed", c.SessionID, c.AskedAt)
			claimed[key] = true
			continue
		}
		_, follows := followed[key]
		wrong.note(!claimed[key] && !(follows && rows.unclaimed[c.SessionID]), "hand-backs of a role that their session had not claimed", c.SessionID, c.AskedAt)
		at := slices.IndexFunc(shown[key], func(h handBack) bool { return h.shows(c) })
		wrong.note(at < 0, "hand-backs that no stop and no stored release shows", c.SessionID, c.AskedAt)
		if at >= 0 {
			shown[key] = slices.Delete(shown[key], at, at+1)
		}
	}
	for key, at := range followed {
		wrong.note(!claimed[key] && !rows.unclaimed[key.session], "follows of a role that their session never claimed", key.session, at)
	}
	for key, left := range shown {
		for _, h := range left {
			wrong.note(h.called, "hand-backs of a stop or of a stored release that the role claims leave out", key.session, h.from)
		}
	}
	for _, what := range slices.Sorted(maps.Keys(wrong)) {
		issues.addf("the record holds %d %s, the first of %s", wrong[what].count, what, wrong[what].first)
	}
	return issues
}
