package envoyload

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// nativePopulationSeed is the seed whose streams draw a native step's session population, whatever
// the run's seed: each live session's topic count and contexts and each absent session's contexts
// (scheduleSessionDraws), so the three engineering seeds of one arm, count and scale share one
// population and one snapshot of it. It is the first engineering seed, whose draws hold the most
// topics of the three at scales 1 and 10.
const nativePopulationSeed = 20903

// nativeLayoutSchedule is the schedule a native layout's audiences are counted over
// (nativeLayoutOf): a measured phase's ramp of 2 minutes and its 15 minutes.
const nativeLayoutSchedule = 17 * time.Minute

// nativeAudienceKey is one family and recipient count of a native layout.
type nativeAudienceKey struct {
	family string
	r      int
}

// nativeAudienceLayout is how many audiences each family and recipient count of the topic families
// and GitHub has (nativeAudienceGroups at most), the audiences a native step lays out and its
// messages take turns on.
type nativeAudienceLayout map[nativeAudienceKey]int

// nativeLayoutOf is a's layout: for each recipient count r > 0 a bucket of a's histogram draws for a
// topic family or GitHub, min(nativeAudienceGroups, ⌈E⌉) audiences, where E is that bucket's
// expected count among the family's messages of a nativeLayoutSchedule schedule. The schedule
// draws each bucket ⌊E⌋ or ⌈E⌉ messages at any seed (profileBucketDraws), so the layout holds an
// audience for each message any seed draws there, and no more. A bucket of a fractional count can
// draw its floor or its ceiling at random, so each gets up to the bucket's whole count.
func nativeLayoutOf(a *ProfileAxes) nativeAudienceLayout {
	layout := nativeAudienceLayout{}
	if a.RecipientsPerMessageByFamily == nil {
		return layout
	}
	expected := map[nativeAudienceKey]float64{}
	for family, buckets := range a.RecipientsPerMessageByFamily.Value {
		if family != nativeGitHubFamily && !slices.Contains(nativeTopicFamilies, family) {
			continue
		}
		messages := math.Round(a.StoredPerSByFamily.Value[family] * nativeLayoutSchedule.Seconds())
		values, shares := recipientShares(buckets)
		for k, v := range values {
			e := shares[k] * messages
			if e <= 0 {
				continue
			}
			for _, r := range slices.Compact([]int{int(math.Floor(v)), int(math.Ceil(v))}) {
				if r > 0 {
					expected[nativeAudienceKey{family, r}] += e
				}
			}
		}
	}
	for key, e := range expected {
		layout[key] = min(nativeAudienceGroups, int(math.Ceil(e-1e-9)))
	}
	return layout
}

// keys are the layout's families and counts in order.
func (l nativeAudienceLayout) keys() []nativeAudienceKey {
	return slices.SortedFunc(maps.Keys(l), func(a, b nativeAudienceKey) int {
		return cmp.Or(strings.Compare(a.family, b.family), cmp.Compare(a.r, b.r))
	})
}

// nativeSchedule is schedule as a native run offers it: no roles, role sends, webhooks or
// question-map requests, and no recipients by kind, the listener's, role service's and Dispatch's
// load, which the record names as not offered; and its sessions' topics and contexts and its
// absent sessions' contexts drawn from a by nativePopulationSeed, not the run's seed.
func nativeSchedule(schedule Schedule, a *ProfileAxes) Schedule {
	schedule.Roles, schedule.RoleSends, schedule.Webhooks, schedule.QuestionMaps = nil, nil, nil, nil
	schedule.Messages = slices.Clone(schedule.Messages)
	for i := range schedule.Messages {
		schedule.Messages[i].Recipients = nil
	}
	topics, contexts, absent := scheduleSessionDraws(a, nativePopulationSeed, len(schedule.Sessions), len(schedule.AbsentSessions))
	schedule.Sessions = slices.Clone(schedule.Sessions)
	for i := range schedule.Sessions {
		schedule.Sessions[i].Topics = topics[i]
		if contexts != nil {
			schedule.Sessions[i].Contexts = contexts[i]
		}
	}
	if schedule.AbsentSessions != nil {
		schedule.AbsentSessions = absent
	}
	return schedule
}

// nativePlan is a native step's layout: each session's contexts and what each follows, the
// absent sessions, the subject of each message of the schedule, and the population they make.
type nativePlan struct {
	contexts map[string][]SessionContext
	absent   []string
	// routed are the subjects of the step's routed messages, each once, in schedule order: the
	// subjects a full-store burst takes in turn (fullStore).
	routed []string
	// raised are, on a margin step, the subject of each routed message with recipients again, in
	// schedule order and as often as the schedule draws it, each on an audience of partition 0's
	// contexts alone: the subjects the margin ladder takes in turn, so its added sources keep the
	// profile's family mix and recipient-count histogram. capped are those whose recipient count
	// was more than partition 0 holds for its class, and so is what it holds.
	raised []string
	capped map[string]bool
	// population is the step's sessions as a snapshot of them holds them (NativePopulation).
	population NativePopulation
}

// marginSubjects are the subjects the margin ladder draws its added sources from, in turn.
func (p *nativePlan) marginSubjects() []string { return p.raised }

// planNative lays out schedule's step in whole sessions, as production's histogram counts each
// message's recipient sessions and every context of a recipient session takes the message: a draw
// of r is r sessions, each with all its contexts. Every context sees the workload's project; the
// session universe is the schedule's sessions, then the absent sessions. For a topic family and for
// GitHub it lays out each audience of layout: audience g of (F, r) is r sessions, each starting at
// its own place in the universe, every context of which follows, for a topic family, an audience
// subject, and for GitHub an audience repository's events, whose repository the broker stand-in
// answers for the workload's project. Each message of family F goes, by F's class
// (profiles_native.go): for a topic family or GitHub, to the audiences of (F, r) in turn; for direct
// mail and a sender notice, whose subject names one session, to a live session in turn, under the
// workload's project where r is 1 and under one no context sees where r is 0; for any other family,
// on a subject of its own with no recipient. It refuses a draw no layout can meet, naming it: more
// sessions than the step holds, a count layout has no audience for, or a direct family's draw of
// more than one. With raise, the count of partitions on a margin step, each audience of layout also
// has an audience of partition 0's sessions alone (nativePlan.raised), r capped at the sessions
// partition 0 holds; a session's contexts all share its partition.
func planNative(schedule *Schedule, layout nativeAudienceLayout, raise uint32) (*nativePlan, error) {
	plan := &nativePlan{contexts: map[string][]SessionContext{}}
	var universe, live []string
	add := func(sid string, count int) {
		contexts := make([]SessionContext, max(count, 1))
		for k := range contexts {
			contexts[k] = SessionContext{Projects: nativeContextProjects(k)}
		}
		plan.contexts[sid] = contexts
		universe = append(universe, sid)
	}
	for _, session := range schedule.Sessions {
		sid := scheduleSessionID(session.ID)
		add(sid, session.Contexts)
		live = append(live, sid)
	}
	for n, count := range schedule.AbsentSessions {
		sid := nativeAbsentSessionID(n + 1)
		plan.absent = append(plan.absent, sid)
		add(sid, count)
	}
	slices.Sort(live)
	follow := func(sid, subject string) {
		for k := range plan.contexts[sid] {
			c := &plan.contexts[sid][k]
			if !slices.Contains(c.Follows, subject) {
				c.Follows = append(c.Follows, subject)
			}
		}
	}
	draw := func(sessions []string, key string, r, g int, follows string) {
		if r == 0 {
			return
		}
		start := (g*len(sessions)/nativeAudienceGroups + int(fnvString(key))) % len(sessions)
		for j := range r {
			follow(sessions[(start+j)%len(sessions)], follows)
		}
	}
	// raised is partition 0's sessions on a margin step, and raisedLive its live ones.
	var raised, raisedLive []string
	if raise > 0 {
		plan.capped = map[string]bool{}
		for _, sid := range universe {
			if native.FanoutPartition(sid, raise) == marginRaised {
				raised = append(raised, sid)
			}
		}
		for _, sid := range live {
			if native.FanoutPartition(sid, raise) == marginRaised {
				raisedLive = append(raisedLive, sid)
			}
		}
		if len(raisedLive) == 0 {
			return nil, fmt.Errorf("native plan: partition %d holds no session of the step, so the margin ladder can add no source for it", marginRaised)
		}
	}
	for _, key := range layout.keys() {
		if key.r > len(universe) {
			return nil, fmt.Errorf("native plan: %s draws %d recipient sessions, and the step holds %d sessions", key.family, key.r, len(universe))
		}
		for g := range layout[key] {
			_, follows := nativeAudience(key, g, false)
			draw(universe, key.family+"/"+strconv.Itoa(key.r), key.r, g, follows)
			if raise > 0 {
				_, raisedFollows := nativeAudience(key, g, true)
				draw(raised, key.family+"/raised/"+strconv.Itoa(key.r), min(key.r, len(raised)), g, raisedFollows)
			}
		}
	}
	raisedNext := 0
	turns := map[nativeAudienceKey]int{}
	next := map[int]int{}
	for i := range schedule.Messages {
		m := &schedule.Messages[i]
		id := fmt.Sprintf("load-%d", i)
		if m.FamilyRecipients == nil || !nativeRoutedFamily(m.Family) {
			m.Subject = nativeUnroutedSubject(m.Family, id)
			continue
		}
		r := *m.FamilyRecipients
		if m.Family == nativeGitHubFamily || slices.Contains(nativeTopicFamilies, m.Family) {
			key := nativeAudienceKey{m.Family, r}
			// A draw of no recipient reaches no audience, so its subjects need none laid out.
			groups := layout[key]
			if r == 0 {
				groups = nativeAudienceGroups
			}
			if groups == 0 {
				return nil, fmt.Errorf("native plan: %s draws %d recipient sessions, which the layout holds no audience of", m.Family, r)
			}
			g := turns[key] % groups
			turns[key]++
			m.Subject, _ = nativeAudience(key, g, false)
			if raise > 0 && r > 0 {
				subject, _ := nativeAudience(key, g, true)
				plan.raised = append(plan.raised, subject)
				plan.capped[subject] = r > len(raised)
			}
			continue
		}
		if r > 1 {
			return nil, fmt.Errorf("native plan: %s draws %d recipient sessions, and its subject names one session", m.Family, r)
		}
		if len(live) == 0 {
			return nil, fmt.Errorf("native plan: %s draws a message to a session, and the step holds no live session", m.Family)
		}
		m.Subject = nativeDirectSubject(m.Family, r, live[next[r]%len(live)])
		next[r]++
		if raise > 0 && r > 0 {
			plan.raised = append(plan.raised, nativeDirectSubject(m.Family, r, raisedLive[raisedNext%len(raisedLive)]))
			raisedNext++
		}
	}
	seen := map[string]bool{}
	for _, m := range schedule.Messages {
		if m.FamilyRecipients != nil && nativeRoutedFamily(m.Family) && !seen[m.Subject] {
			seen[m.Subject] = true
			plan.routed = append(plan.routed, m.Subject)
		}
	}
	plan.population = populationOf(schedule, plan)
	return plan, nil
}

// nativeAudience is audience g of key, partition 0's own where raised: the subject a message to it
// goes on and the subject its sessions' contexts follow. A topic family's audience follows its
// subject; GitHub's follows every event of its repository. Key's count 0 is the audience of no
// session.
func nativeAudience(key nativeAudienceKey, g int, raised bool) (subject, follows string) {
	if key.family == nativeGitHubFamily {
		repo := nativeGitHubRepository(key.r, g)
		if raised {
			repo = nativeRaisedGitHubRepository(key.r, g)
		}
		owner, name, _ := strings.Cut(repo, "/")
		prefix := contracts.GithubTopicPrefix + owner + "." + name + "."
		return prefix + "push", prefix + ">"
	}
	token := fmt.Sprintf("load-r%d-g%d", key.r, g)
	if raised {
		token = fmt.Sprintf("load-raised-r%d-g%d", key.r, g)
	}
	subject = nativeTopicSubject(key.family, token)
	return subject, subject
}

// NativePopulation is a native step's session population, which a snapshot of it holds: the SHA-256
// of every session's id, topics and contexts with what each follows, the live and the absent ones
// apart, in the step's order (Digest), how its draws were made (DrawKey), its sessions, contexts and
// the registration sources their starts store (three head records a context: its creation, its
// registration and its confirmation), and its follows a session.
type NativePopulation struct {
	Digest              string        `json:"digest"`
	DrawKey             string        `json:"draw_key"`
	Sessions            int           `json:"sessions"`
	AbsentSessions      int           `json:"absent_sessions"`
	Contexts            int           `json:"contexts"`
	RegistrationSources int           `json:"registration_sources"`
	Follows             NativeFollows `json:"follows_per_session"`
}

// NativeFollows is a population's follows a session against the profile's topics_per_session: each
// live session's topics, from the profile's own axis, and its audience follows, the subjects its
// contexts follow so that each message reaches the sessions its histogram drew, a live session's
// mean and an absent session's apart, and a live session's sum of both beside the profile's mean of
// topics_per_session.
type NativeFollows struct {
	SessionTopics        float64 `json:"session_topics"`
	AudienceFollows      float64 `json:"audience_follows"`
	Total                float64 `json:"total"`
	AbsentAudienceFollow float64 `json:"absent_audience_follows"`
	ProfileTopics        float64 `json:"profile_topics_per_session"`
}

// nativeDrawKey names how a population's draws were made.
var nativeDrawKey = fmt.Sprintf("seed %d: session-topics, session-contexts, absent-contexts; audiences of min(%d, ⌈E⌉) over a %s schedule",
	nativePopulationSeed, nativeAudienceGroups, nativeLayoutSchedule)

// registrationSourcesPerContext are the head records a native start of one context stores in
// ENVOY_NOTIFICATIONS through the context bucket's source: its creation, its registration and its
// confirmation (NATSNativeOps.Register).
const registrationSourcesPerContext = 3

// populationOf is the population of plan, laid out from schedule, whose sessions' topics are
// schedule's.
func populationOf(schedule *Schedule, plan *nativePlan) NativePopulation {
	sum := sha256.New()
	p := NativePopulation{DrawKey: nativeDrawKey, Sessions: len(schedule.Sessions), AbsentSessions: len(plan.absent)}
	var topics, liveFollows, absentFollows int
	write := func(kind, sid string, topicCount int) int {
		contexts := plan.contexts[sid]
		fmt.Fprintf(sum, "%s %s %d %d\n", kind, sid, topicCount, len(contexts))
		for _, c := range contexts {
			fmt.Fprintf(sum, "\t%s|%s\n", strings.Join(c.Projects, ","), strings.Join(c.Follows, ","))
		}
		p.Contexts += len(contexts)
		if len(contexts) == 0 {
			return 0
		}
		return len(contexts[0].Follows)
	}
	for _, session := range schedule.Sessions {
		topics += session.Topics
		liveFollows += write("live", scheduleSessionID(session.ID), session.Topics)
	}
	for _, sid := range plan.absent {
		absentFollows += write("absent", sid, 0)
	}
	p.Digest = hex.EncodeToString(sum.Sum(nil))
	p.RegistrationSources = registrationSourcesPerContext * p.Contexts
	if p.Sessions > 0 {
		p.Follows.SessionTopics = float64(topics) / float64(p.Sessions)
		p.Follows.AudienceFollows = float64(liveFollows) / float64(p.Sessions)
	}
	if p.AbsentSessions > 0 {
		p.Follows.AbsentAudienceFollow = float64(absentFollows) / float64(p.AbsentSessions)
	}
	p.Follows.Total = p.Follows.SessionTopics + p.Follows.AudienceFollows
	return p
}

// profileTopicsPerSession is the mean of a's topics_per_session.
func profileTopicsPerSession(a *ProfileAxes) float64 {
	mean := 0.0
	for _, bucket := range a.TopicsPerSession.Value {
		mean += bucket.Topics * bucket.Share
	}
	return mean
}

// planNativeStep is the plan of a native step of schedule at profile, raising partition 0 of
// raise partitions on a margin step and none where raise is 0, with schedule as the native run
// offers it (nativeSchedule) and its population's follows held against profile's
// topics_per_session.
func planNativeStep(schedule Schedule, profile ResolvedProfile, raise uint32) (*nativePlan, Schedule, error) {
	schedule = nativeSchedule(schedule, &profile.Axes)
	plan, err := planNative(&schedule, nativeLayoutOf(&profile.Axes), raise)
	if err != nil {
		return nil, Schedule{}, err
	}
	plan.population.Follows.ProfileTopics = profileTopicsPerSession(&profile.Axes)
	return plan, schedule, nil
}

// phaseRaise is the partitions a native phase's plan raises partition 0 of: a margin phase's
// count, and none for any other.
func phaseRaise(phase EffectivePhase, partitions uint32) uint32 {
	if phase.Margin != nil {
		return partitions
	}
	return 0
}

// nativePhasePlan is the plan of a native phase's first step at profile for a run of seed on
// partitions (planNativeStep), from the schedule the run builds for it: the render and a snapshot's
// identity read its population from it.
func nativePhasePlan(phase EffectivePhase, profile ResolvedProfile, seed int64, partitions uint32) (*nativePlan, error) {
	duration := phase.Duration
	if phase.StepDuration > 0 {
		duration = phase.StepDuration
	}
	schedule, err := BuildSchedule(profile, seed, duration+phase.Ramp)
	if err != nil {
		return nil, err
	}
	plan, _, err := planNativeStep(schedule, profile, phaseRaise(phase, partitions))
	return plan, err
}
