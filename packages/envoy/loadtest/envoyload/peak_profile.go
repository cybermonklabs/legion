package envoyload

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/listenerwire"
)

var peakFamilies = []string{"github", "legion", "dispatch", "agent", "envoy_kept", "envoy_resume", "envoy_github_rate", "slack", "other"}

const peakRepository = "notifications.github.example-org.profile-repo"

// firstConnectedRole numbers the roles, none of which a session claims, of the sends that ask for a
// connected session. Each other role of the schedule has a lower number.
const firstConnectedRole = 2_000_000

type peakKeep struct {
	at, exchangeAt, claimAt, completedBy time.Duration
	role, holder, sender                 int
	beforeTopics, afterTopics            []string
}

type peakServiceRole struct {
	name    string
	filters []string
	real    bool
}

type peakServiceReader struct{ role, replica int }

type peakConstruction struct {
	projects        int
	ramp            time.Duration
	keeps           []peakKeep
	connected       []peakRoleRequest
	serviceRoles    []peakServiceRole
	serviceReaders  map[int]peakServiceReader
	serviceFactor   int
	roleRequests    int
	stateMessages   int64
	settle          time.Duration
	lastPublication time.Duration
}

type peakRoleRequest struct {
	at           time.Duration
	role, sender int
}

type peakCause struct {
	family, kind, subject, event, action string
	count                                int
	minutes                              []int
	pinned                               int
	at                                   time.Duration
	role, sender, target                 int
}

type peakTopicState struct {
	at     time.Duration
	topics []string
}

type peakBuilder struct {
	s                       Schedule
	p                       *peakConstruction
	axes                    ProfileAxes
	config                  *ProfileConstruction
	counts                  map[string]int
	gh                      map[string][2]int
	causes                  []peakCause
	follows                 map[string][]int
	senders, directs, churn []int
	topics, roleTopics      [][]string
	topicHistory            [][]peakTopicState
	slackArrivals           int
	serial, unit, slack     int
}

func peakAllocate(count int, weights []float64) []int {
	result := make([]int, len(weights))
	var total float64
	for _, weight := range weights {
		total += weight
	}
	if count <= 0 || total <= 0 {
		return result
	}
	order := make([]int, len(weights))
	remainders := make([]float64, len(weights))
	used := 0
	for i, weight := range weights {
		exact := float64(count) * weight / total
		result[i] = int(math.Floor(exact))
		remainders[i], order[i] = exact-float64(result[i]), i
		used += result[i]
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Or(cmp.Compare(remainders[b], remainders[a]), cmp.Compare(a, b)) })
	for _, i := range order[:count-used] {
		result[i]++
	}
	return result
}

func peakNear(value float64) int { return int(math.Floor(value + 0.5)) }

func peakSpreadItems[T any](items []T) []T {
	out := make([]T, len(items))
	if len(items) == 0 {
		return out
	}
	gcd := func(a, b int) int {
		for b != 0 {
			a, b = b, a%b
		}
		return a
	}
	step := 977
	for gcd(step, len(items)) != 1 {
		step += 2
	}
	for i := range out {
		out[i] = items[i*step%len(items)]
	}
	return out
}

func peakSpread(ids []int) []int { return peakSpreadItems(ids) }

func checkPeakAxesApart(multipliers map[string]float64) error {
	families := func(axis string) []string {
		factor, multiplied := multipliers[axis]
		switch {
		case !multiplied || factor == 1:
			return nil
		case axis == "stored_per_s_by_family" || axis == "recipients_per_message_by_kind":
			return peakFamilies
		case axis == "webhook_deliveries_per_s":
			return []string{"github"}
		case axis == "session_starts_and_ends_per_min" && factor == 2:
			return []string{"envoy_resume"}
		case axis == "role_sends_per_s" && factor < 1:
			return []string{"agent", "envoy_kept"}
		}
		return nil
	}
	setBy := map[string]string{}
	for _, axis := range profileAxisNames {
		for _, family := range families(axis) {
			if other, set := setBy[family]; set {
				return fmt.Errorf("profiles: %s and %s both set the %s stores, so one overwrites the other; multiply them in phases of their own", other, axis, family)
			}
			setBy[family] = axis
		}
	}
	return nil
}

func buildRampedSchedule(profile ResolvedProfile, seed int64, ramp, steady time.Duration) (Schedule, error) {
	if seed == 0 {
		return Schedule{}, errors.New("profiles schedule: seed must not be zero")
	}
	if steady < time.Minute {
		return Schedule{}, errors.New("profiles schedule: duration must contain a complete burst minute")
	}
	if ramp < 0 || ramp > time.Duration(1<<63-1)-steady {
		return Schedule{}, errors.New("profiles schedule: ramp must be nonnegative and ramp plus steady must be representable")
	}
	offered := profile.Axes
	if offered.QuestionMapPerS.Value == 0 {
		offered.QuestionMapPerS.Value = 1
	}
	if err := offered.validate(); err != nil {
		return Schedule{}, err
	}
	config := &profile.construction
	if err := config.validate(); err != nil {
		return Schedule{}, err
	}
	m := profile.constructionScale
	if m == 0 {
		var err error
		m, err = strconv.ParseFloat(profile.Scale, 64)
		if err != nil {
			return Schedule{}, err
		}
	}
	if !positiveProfileNumber(m) {
		return Schedule{}, errors.New("physical schedule: invalid scale")
	}
	axis := func(name string) float64 {
		if value, ok := profile.constructionAxes[name]; ok {
			return value
		}
		return 1
	}
	stress := profile.constructionStress
	if stress == 0 {
		stress = 1
	}
	p := &peakConstruction{projects: config.Projects, ramp: ramp, serviceFactor: max(1, peakNear(axis("recipients_per_message_by_kind")*stress)), settle: 5 * time.Second}
	b := peakBuilder{s: Schedule{Version: profile.Version, Scale: profile.Scale, Seed: seed, Duration: ramp + steady}, p: p, axes: profile.Axes, config: config,
		counts: map[string]int{}, gh: map[string][2]int{}, follows: map[string][]int{}, unit: 1}
	if m == math.Trunc(m) {
		b.unit = int(m)
	}
	unitSeconds := steady.Seconds() * m / float64(b.unit)
	normalized, baseCounts := map[string]float64{}, map[string]int{}
	weights := make([]float64, len(peakFamilies))
	var rate float64
	for i, family := range peakFamilies {
		normalized[family] = profile.Axes.StoredPerSByFamily.Value[family] / m / axis("stored_per_s_by_family")
		weights[i] = normalized[family]
		rate += weights[i]
	}
	baseTotal := peakNear(rate * unitSeconds)
	for i, count := range peakAllocate(baseTotal, weights) {
		baseCounts[peakFamilies[i]] = count
	}
	roleRate := profile.Axes.RoleSendsPerS.Value / m / axis("role_sends_per_s")
	roleBase := peakNear(roleRate * unitSeconds)
	outcomes := peakAllocate(roleBase, []float64{config.RoleOutcomes.Value["delivered"], config.RoleOutcomes.Value["kept"], config.RoleOutcomes.Value["refused"]})
	d, k, u := outcomes[0], outcomes[1], outcomes[2]
	direct := peakNear(unitSeconds * config.DirectPerS.Value)
	baseCounts["agent"], baseCounts["envoy_kept"] = d+k+direct, 3*k
	baseCounts["other"] = baseTotal
	for _, family := range peakFamilies {
		if family != "other" {
			baseCounts["other"] -= baseCounts[family]
		}
	}
	for _, family := range peakFamilies {
		b.counts[family] = baseCounts[family] * b.unit
	}
	d, k, u, direct = d*b.unit, k*b.unit, u*b.unit, direct*b.unit
	requests := roleBase * b.unit
	if factor := axis("stored_per_s_by_family"); factor != 1 {
		familyFactor, requestFactor := factor, 1.0
		if factor == 2 {
			familyFactor, requestFactor = config.StoresFamilyFactor.Value, config.StoresRoleFactor.Value
		}
		for _, family := range peakFamilies {
			b.counts[family] = peakNear(unitSeconds*normalized[family]*familyFactor) * b.unit
		}
		k = peakNear(float64(b.counts["envoy_kept"]) / 3)
		b.counts["envoy_kept"] = 3 * k
		requests = peakNear(roleRate*unitSeconds*requestFactor) * b.unit
		d, u, direct = requests-k, 0, b.counts["agent"]-requests
	}
	if factor := axis("recipients_per_message_by_kind"); factor != 1 {
		familyFactor, requestFactor := 1.0, factor
		if factor == 2 {
			familyFactor, requestFactor = config.RecipientsFamilyFactor.Value, config.RecipientsRoleFactor.Value
		}
		for _, family := range peakFamilies {
			b.counts[family] = peakNear(unitSeconds*normalized[family]*familyFactor) * b.unit
		}
		requests = peakNear(roleRate*unitSeconds*requestFactor) * b.unit
		k = outcomes[1] * b.unit
		d, u, direct = requests-k, 0, 0
		b.counts["github"], b.counts["slack"], b.counts["envoy_kept"], b.counts["agent"] = baseCounts["github"]*b.unit, baseCounts["slack"]*b.unit, 3*k, requests
		if factor == 2 {
			b.counts["envoy_github_rate"] = peakNear(unitSeconds*config.RecipientsQuietRatePerS.Value) * b.unit
		}
	}
	connected := max(0, peakNear(float64(roleBase*b.unit)*(axis("role_sends_per_s")-1)))
	if axis("role_sends_per_s") < 1 {
		requests = peakNear(float64(roleBase*b.unit) * axis("role_sends_per_s"))
		parts := peakAllocate(requests, []float64{float64(d), float64(k), float64(u)})
		d, k, u = parts[0], parts[1], parts[2]
		b.counts["agent"], b.counts["envoy_kept"] = d+k+direct, 3*k
	}
	p.roleRequests = requests + connected
	if direct < 0 || d < 0 || k < 0 {
		return Schedule{}, errors.New("physical schedule: negative role or direct outcome")
	}
	if err := b.prepareSessions(k, profile.Axes.RolesHeld.Value); err != nil {
		return Schedule{}, err
	}
	turn := peakNear(profile.Axes.SessionStartsAndEndsPerMin.Value*steady.Minutes()/float64(b.unit)) * b.unit
	if axis("session_starts_and_ends_per_min") == 2 {
		turn = peakNear(unitSeconds*normalized["envoy_resume"]*config.TurnoverResumeFactor.Value) * b.unit
		b.counts["envoy_resume"] = turn
	}
	if turn > b.counts["envoy_resume"] {
		return Schedule{}, errors.New("physical schedule: session ends exceed the resume-family store budget")
	}
	ghRate := 0.0
	for _, value := range profile.Axes.WebhookDeliveriesPerS.Value["github"] {
		ghRate += value / m / axis("webhook_deliveries_per_s")
	}
	arrivals, notifying := peakGitHubCounts(baseCounts["github"], peakNear(unitSeconds*ghRate), config.NotifyingShares.Value, config.NonNotifyingShares.Value)
	for event, count := range arrivals {
		b.gh[event] = [2]int{count * b.unit, notifying[event] * b.unit}
	}
	if factor := axis("webhook_deliveries_per_s"); factor != 1 {
		fixedFactor, familyFactor := factor, 1.0
		if factor == 2 {
			fixedFactor, familyFactor = config.WebhooksFixedFactor.Value, config.WebhooksFamilyFactor.Value
		}
		for event, pair := range b.gh {
			switch event {
			case "check_run", "check_suite", "workflow_run":
				pair[0], pair[1] = peakNear(float64(pair[0])*factor), 0
			default:
				pair[0] = int(math.Ceil(profile.Axes.WebhookDeliveriesPerS.Value["github"][event]*steady.Seconds()/factor*fixedFactor - 1e-10))
				pair[1] = pair[0]
			}
			b.gh[event] = pair
		}
		b.counts["github"] = int(math.Floor(unitSeconds*normalized["github"]*familyFactor)) * b.unit
		left := b.counts["github"]
		for _, pair := range b.gh {
			left -= pair[1]
		}
		if left < 0 {
			return Schedule{}, errors.New("physical schedule: fixed webhook publications exceed the GitHub store budget")
		}
		for _, event := range []string{"workflow_run", "check_run"} {
			pair := b.gh[event]
			pair[1] = min(left, pair[0])
			left -= pair[1]
			b.gh[event] = pair
		}
		if left != 0 {
			return Schedule{}, errors.New("physical schedule: GitHub notifying budget is infeasible")
		}
	}
	if err := b.prepareKeeps(k, ramp, steady); err != nil {
		return Schedule{}, err
	}
	add := func(family, kind, subject string, count int) {
		b.causes = append(b.causes, peakCause{family: family, kind: kind, subject: subject, count: count, pinned: -1})
	}
	add("agent", "role", contracts.LegacyAgentSubject(scheduleSessionID(b.s.Roles[0].Session)), d)
	add("legion", "refused", bus.LegionWakeTopic, u)
	add("agent", "direct", contracts.LegacyAgentSubject(scheduleSessionID(b.directs[0])), direct)
	add("envoy_resume", "churn", bus.SessionResumeSubject(scheduleSessionID(b.churn[0])), turn)
	fresh := 0
	for _, event := range slices.Sorted(maps.Keys(b.gh)) {
		pair := b.gh[event]
		fresh += pair[1]
		for _, action := range peakActions(event, true) {
			b.causes = append(b.causes, peakCause{family: "github", kind: "webhook", event: event, action: action.name, subject: peakWebhookSubject(event, action.name, 1), count: action.count(pair[1]), pinned: -1})
		}
	}
	add("github", "residual", peakRepository+".push.branch.residual", b.counts["github"]-fresh)
	add("dispatch", "dispatch", "notifications.dispatch.issue.PROFILE1.PROFILE1-1.updated", b.counts["dispatch"])
	b.slack = baseCounts["slack"] * b.unit
	b.slackArrivals = b.slack
	if axis("webhook_deliveries_per_s") != 1 {
		b.slackArrivals = peakNear(profile.Axes.WebhookDeliveriesPerS.Value["slack"]["event_callback"] * steady.Seconds())
	}
	add("slack", "slack", "notifications.slack.TPROFILE.C1.message", b.slack)
	add("slack", "residual", "notifications.slack.TPROFILE.COTHER.message", b.counts["slack"]-b.slack)
	ready := 0
	for _, phase := range config.ListenerReadySeconds {
		for at := time.Duration(phase * float64(time.Second)); at < steady; at += 5 * time.Minute {
			b.causes = append(b.causes, peakCause{family: "legion", kind: "ready", subject: bus.LegionWakeTopic, count: 1, pinned: int(at / time.Minute), at: ramp + at})
			ready++
		}
	}
	readyBudget := ready * b.unit
	add("legion", "ready-padding", bus.LegionWakeTopic, readyBudget-ready)
	add("legion", "state", contracts.LegionStateSubject("PROFILE1"), b.counts["legion"]-k-u-readyBudget)
	add("envoy_resume", "residual", bus.SessionResumeSubject("profile"), b.counts["envoy_resume"]-turn)
	realRate := 0
	for at := time.Duration(config.RatePhaseSeconds * float64(time.Second)); at < steady; at += time.Minute {
		b.causes = append(b.causes, peakCause{family: "envoy_github_rate", kind: "real-rate", subject: contracts.GithubRateSubject("none", "dispatch", ""), count: 1, pinned: int(at / time.Minute), at: ramp + at})
		realRate++
	}
	add("envoy_github_rate", "rate", contracts.GithubRateSubject("none", "dispatch", ""), b.counts["envoy_github_rate"]-realRate)
	add("other", "residual", "notifications.load.other.profile", b.counts["other"])
	for _, cause := range b.causes {
		if cause.count < 0 {
			return Schedule{}, fmt.Errorf("physical schedule: negative %s %s residual", cause.family, cause.kind)
		}
	}
	if err := b.allocateMinutes(steady); err != nil {
		return Schedule{}, err
	}
	if err := b.assignFollowers(direct, stress != 1); err != nil {
		return Schedule{}, err
	}
	b.s.resolved = &resolvedSchedule{sessionTopics: map[int][]string{}, serviceFilters: map[int][]string{}, profile: p}
	if err := b.materialize(steady, connected); err != nil {
		return Schedule{}, err
	}
	if err := b.prepareRegistrations(steady); err != nil {
		return Schedule{}, err
	}
	if ramp > 0 {
		if err := b.appendRamp(ramp); err != nil {
			return Schedule{}, err
		}
	}
	b.sort()
	if err := b.prepareServices(); err != nil {
		return Schedule{}, err
	}
	if err := b.s.validatePhysical(); err != nil {
		return Schedule{}, err
	}
	return b.s, nil
}

func (b *peakBuilder) prepareSessions(fresh int, heldTarget float64) error {
	live := peakNear(b.axes.LiveSessions.Value)
	if live < 3 {
		return errors.New("physical schedule: causal profile requires three distinct sessions")
	}
	weights := make([]float64, len(b.axes.TopicsPerSession.Value))
	for i, bucket := range b.axes.TopicsPerSession.Value {
		weights[i] = bucket.Share
	}
	interval := registrationInterval(float64(live), b.axes.RegistrationsPerS.Value)
	if interval <= 0 {
		return errors.New("physical schedule: unrepresentable registration interval")
	}
	for i, count := range peakAllocate(live, weights) {
		for range count {
			b.s.Sessions = append(b.s.Sessions, ProfileSession{ID: len(b.s.Sessions), Topics: peakNear(b.axes.TopicsPerSession.Value[i].Topics), RegistrationInterval: interval})
		}
	}
	b.topics, b.roleTopics = make([][]string, live), make([][]string, live)
	minimum := b.s.Sessions[0].Topics
	for _, session := range b.s.Sessions {
		minimum = min(minimum, session.Topics)
	}
	var small []int
	for _, session := range b.s.Sessions {
		if session.Topics == minimum {
			small = append(small, session.ID)
		}
	}
	if len(small) < 3 {
		return errors.New("physical schedule: sender, direct and churn pools need distinct minimum-topic sessions")
	}
	third := len(small) / 3
	b.senders, b.directs, b.churn = small[:third], small[third:2*third], small[2*third:]
	held, eligible := peakNear(heldTarget), 0
	for _, session := range b.s.Sessions {
		if session.Topics > minimum {
			eligible++
		}
	}
	if held <= eligible {
		held = min(held, max(0, eligible-fresh))
	}
	if held < 1 {
		return errors.New("physical schedule: no initial held role")
	}
	for level, assigned := 0, 0; assigned < held+fresh; level++ {
		before := assigned
		for _, session := range b.s.Sessions {
			if session.Topics <= minimum || session.Topics-1 <= level {
				continue
			}
			role := assigned
			assigned++
			b.roleTopics[session.ID] = append(b.roleTopics[session.ID], contracts.RoleTopicPrefix+scheduleRoleID(role))
			if role < held {
				b.s.Roles = append(b.s.Roles, ProfileRole{ID: role, Session: session.ID})
			} else {
				b.p.keeps = append(b.p.keeps, peakKeep{role: role, holder: session.ID, sender: b.senders[(role-held)%len(b.senders)]})
			}
			if assigned == held+fresh {
				break
			}
		}
		if assigned == before {
			return errors.New("physical schedule: held roles and fresh claims exceed actual topic capacity")
		}
	}
	for _, session := range b.s.Sessions {
		b.topics[session.ID] = append([]string{contracts.LegacyAgentSubject(scheduleSessionID(session.ID))}, b.roleTopics[session.ID]...)
	}
	return nil
}

func (b *peakBuilder) prepareKeeps(count int, ramp, steady time.Duration) error {
	if len(b.p.keeps) != count {
		return errors.New("physical schedule: fresh role count mismatch")
	}
	for i := range b.p.keeps {
		keep := &b.p.keeps[i]
		at := 4*time.Second + time.Duration(float64(steady-12*time.Second)*float64(2*i+1)/float64(2*count))
		for range 4 {
			if at%time.Minute > 56*time.Second {
				at = (at/time.Minute+1)*time.Minute + 3*time.Second
			}
			latest := time.Duration(-1)
			for _, phase := range b.config.ListenerSweepSeconds {
				for sweep := time.Duration(phase * float64(time.Second)); sweep < steady+5*time.Minute; sweep += 5 * time.Minute {
					if sweep >= at-2*time.Second && sweep <= at+3500*time.Millisecond {
						latest = max(latest, sweep)
					}
				}
			}
			if latest < 0 {
				break
			}
			at = latest + 3*time.Second
		}
		keep.at, keep.exchangeAt, keep.claimAt, keep.completedBy = ramp+at, ramp+at+990*time.Millisecond, ramp+at+time.Second, ramp+at+3500*time.Millisecond
		if keep.completedBy >= ramp+steady || at/time.Minute != (keep.completedBy-ramp)/time.Minute {
			return errors.New("physical schedule: keep completion leaves its measured minute")
		}
		for _, row := range []struct {
			family, kind, subject string
			count                 int
			at                    time.Duration
		}{
			{"envoy_kept", "kept", bus.KeptRoleSubject(scheduleRoleID(keep.role)), 1, keep.at},
			{"envoy_kept", "cursor", bus.KeptRoleCursorSubject(scheduleRoleID(keep.role)), 2, keep.completedBy},
			{"agent", "forward", contracts.LegacyAgentSubject(scheduleSessionID(keep.holder)), 1, keep.completedBy},
			{"legion", "keep-wake", bus.LegionWakeTopic, 1, keep.at},
		} {
			b.causes = append(b.causes, peakCause{family: row.family, kind: row.kind, subject: row.subject, count: row.count, pinned: int(at / time.Minute), at: row.at, role: keep.role, sender: keep.sender, target: keep.holder})
		}
	}
	return nil
}

func (b *peakBuilder) allocateMinutes(steady time.Duration) error {
	minutes := int((steady + time.Minute - 1) / time.Minute)
	total := 0
	for _, count := range b.counts {
		total += count
	}
	peak := peakNear(b.axes.Burst.Value)
	targets := make([]int, minutes)
	if total < peak {
		return fmt.Errorf("profiles schedule: a %s steady window stores %d messages, fewer than the %d of its busiest minute; use a longer steady window", steady, total, peak)
	}
	targets[0] = peak
	if minutes == 1 {
		if total != peak {
			return errors.New("profiles schedule: stores exceed the single complete burst minute")
		}
	} else {
		two := peakNear(120 * b.axes.Burst.TwoMinutePerS)
		if two == 0 {
			two = min(total, 2*peak-1)
		}
		if two < peak || two > 2*peak {
			return errors.New("profiles schedule: stored two-minute burst is infeasible")
		}
		if total < two {
			return fmt.Errorf("profiles schedule: a %s steady window stores %d messages, fewer than the %d of its two-minute burst; use a longer steady window", steady, total, two)
		}
		targets[1] = two - peak
		if minutes == 2 {
			if total != two {
				return errors.New("profiles schedule: stores do not fit two complete burst minutes")
			}
		} else {
			weights := make([]float64, minutes-2)
			for i := range weights {
				weights[i] = float64(min(time.Minute, steady-time.Duration(i+2)*time.Minute))
			}
			copy(targets[2:], peakAllocate(total-two, weights))
		}
	}
	for i, count := range targets {
		if count > peak || i > 0 && b.axes.Burst.TwoMinutePerS > 0 && count+targets[i-1] > peakNear(120*b.axes.Burst.TwoMinutePerS) {
			return errors.New("profiles schedule: burst is below the busiest minute required by stored_per_s_by_family")
		}
	}
	left := slices.Clone(targets)
	for i := range b.causes {
		cause := &b.causes[i]
		if cause.pinned >= 0 {
			cause.minutes = make([]int, minutes)
			cause.minutes[cause.pinned] = cause.count
			left[cause.pinned] -= cause.count
		}
	}
	for minute, count := range left {
		if count < 0 {
			demand := map[string]int{}
			for _, cause := range b.causes {
				if cause.pinned == minute {
					demand[cause.family+" "+cause.kind] += cause.count
				}
			}
			return fmt.Errorf("physical schedule: pinned causal stores exceed minute capacity: minute %d of the %s steady window, counted from 0, holds %d stores and its pinned causes need %d: %v; use a longer steady window", minute, steady, targets[minute], targets[minute]-count, demand)
		}
	}
	for i := range b.causes {
		cause := &b.causes[i]
		if cause.pinned >= 0 {
			continue
		}
		weights := make([]float64, minutes)
		for j, count := range left {
			weights[j] = float64(count)
		}
		cause.minutes = peakAllocate(cause.count, weights)
		for j, count := range cause.minutes {
			left[j] -= count
			if left[j] < 0 {
				return errors.New("physical schedule: causal store transport exceeds minute capacity")
			}
		}
	}
	for _, count := range left {
		if count != 0 {
			return errors.New("physical schedule: causal stores do not conserve the complete family budget")
		}
	}
	return nil
}

func (b *peakBuilder) assignFollowers(direct int, fanout bool) error {
	total := 0
	for _, count := range b.counts {
		total += count
	}
	buckets := b.axes.RecipientsPerMessageByKind.Value[RecipientSession]
	shares := make([]float64, len(buckets))
	for i, bucket := range buckets {
		shares[i] = bucket.Share
	}
	rows := map[int]int{}
	for i, count := range peakAllocate(total/b.unit, shares) {
		value := buckets[i].Recipients
		lo, hi := int(math.Floor(value)), int(math.Ceil(value))
		upper := peakNear(float64(count) * (value - float64(lo)))
		if lo > 0 {
			rows[lo] += (count - upper) * b.unit
		}
		if hi > 0 {
			rows[hi] += upper * b.unit
		}
	}
	if fanout {
		smallest := math.MaxInt
		for size, count := range rows {
			if count > 0 {
				smallest = min(smallest, size)
			}
		}
		if smallest == math.MaxInt {
			return errors.New("physical schedule: fanout has no positive recipient bucket")
		}
		rows[smallest] -= direct / smallest
	} else {
		rows[1] -= direct
	}
	for _, count := range rows {
		if count < 0 {
			return errors.New("physical schedule: direct sends exceed ordinary-session store rows")
		}
	}
	minimum := b.s.Sessions[0].Topics
	for _, session := range b.s.Sessions {
		minimum = min(minimum, session.Topics)
	}
	var eligible []int
	for _, session := range b.s.Sessions {
		if session.Topics > minimum && len(b.topics[session.ID]) < session.Topics {
			eligible = append(eligible, session.ID)
		}
	}
	eligible = peakSpread(eligible)
	copies := 0
	for size, count := range rows {
		copies += size * count
	}
	groups, demand := map[int]int{}, 0
	limit := len(eligible) / b.unit
	for _, size := range slices.Sorted(maps.Keys(rows)) {
		count := rows[size]
		if count <= 0 {
			continue
		}
		groups[size] = min(count/b.unit, max(1, len(eligible)/b.unit*count/max(1, copies)))
		if groups[size] < 1 {
			return errors.New("physical schedule: positive recipient bucket has no complete cohort per scale unit")
		}
		demand += size * groups[size]
	}
	for demand > limit {
		changed := false
		for _, size := range slices.SortedFunc(maps.Keys(groups), func(a, c int) int { return cmp.Compare(c, a) }) {
			if groups[size] > 1 {
				groups[size]--
				demand -= size
				changed = true
				break
			}
		}
		if !changed {
			return errors.New("physical schedule: distinct follower identities cannot fit every cohort")
		}
	}
	for _, size := range slices.Sorted(maps.Keys(groups)) {
		extra := min(rows[size]/b.unit-groups[size], (limit-demand)/size)
		groups[size] += extra
		demand += extra * size
	}
	for size, count := range groups {
		groups[size] = count * b.unit
	}
	pairLeft := map[string]int{}
	for _, cause := range b.causes {
		if cause.kind == "webhook" {
			pairLeft[cause.event+"/"+cause.action] = cause.count
		}
	}
	cursor, serial, dispatchRows := 0, 0, 0
	firstDispatch := true
	for _, size := range slices.Sorted(maps.Keys(groups)) {
		weights := make([]float64, groups[size])
		for i := range weights {
			weights[i] = 1
		}
		partition := peakAllocate(rows[size], weights)
		if serial == 0 && b.slack > 0 {
			partition[0] = min(partition[0], b.slack)
			if len(partition) == 1 && partition[0] != rows[size] {
				return errors.New("physical schedule: Slack-only cohort cannot hold the complete recipient bucket")
			}
			if len(partition) > 1 {
				copy(partition[1:], peakAllocate(rows[size]-partition[0], weights[1:]))
			}
		}
		for _, count := range partition {
			if count <= 0 || cursor+size > len(eligible) {
				return errors.New("physical schedule: reserved cohort has insufficient distinct followers")
			}
			ids := slices.Clone(eligible[cursor : cursor+size])
			cursor += size
			serial++
			cohort := peakCause{kind: "cohort", count: count, target: 100000 + serial, sender: -1}
			if serial == 1 && b.slack > 0 {
				cohort.family = "slack"
				cohort.subject = contracts.SlackSubject("TPROFILE", fmt.Sprintf("C%d", cohort.target), "message")
			} else if serial%2 == 0 {
				best := ""
				for _, key := range slices.Sorted(maps.Keys(pairLeft)) {
					if !strings.HasPrefix(key, "merge_group/") && pairLeft[key] >= count && (best == "" || pairLeft[key] >= pairLeft[best]) {
						best = key
					}
				}
				if best == "" {
					return errors.New("physical schedule: notifying GitHub shapes cannot fill a reserved followed cohort")
				}
				cohort.family = "github"
				cohort.event, cohort.action, _ = strings.Cut(best, "/")
				cohort.subject = peakWebhookSubject(cohort.event, cohort.action, cohort.target)
				pairLeft[best] -= count
			} else {
				cohort.family = "dispatch"
				cohort.subject = fmt.Sprintf("notifications.dispatch.issue.PROFILE1.PROFILE1-%d.updated", cohort.target)
				if firstDispatch {
					cohort.sender = ids[0]
					firstDispatch = false
				}
				dispatchRows += count
			}
			b.follows[cohort.subject] = ids
			for _, id := range ids {
				b.topics[id] = append(b.topics[id], cohort.subject)
			}
			b.causes = append(b.causes, cohort)
		}
	}
	if dispatchRows > b.counts["dispatch"] {
		return errors.New("physical schedule: followed Dispatch rows exceed its complete store budget")
	}
	return nil
}

func (b *peakBuilder) prepareTopicHistory() {
	b.topicHistory = make([][]peakTopicState, len(b.s.Sessions))
	fresh := map[string]bool{}
	for _, keep := range b.p.keeps {
		fresh[contracts.RoleTopicPrefix+scheduleRoleID(keep.role)] = true
	}
	for _, session := range b.s.Sessions {
		needed := make([]string, 0, session.Topics)
		for _, topic := range b.topics[session.ID] {
			if !fresh[topic] {
				needed = append(needed, topic)
			}
		}
		b.topicHistory[session.ID] = append(b.topicHistory[session.ID], peakTopicState{topics: physicalTopics(needed, session.Topics)})
		for _, keep := range b.p.keeps {
			if keep.holder != session.ID {
				continue
			}
			needed = append(slices.Clone(needed), contracts.RoleTopicPrefix+scheduleRoleID(keep.role))
			b.topicHistory[session.ID] = append(b.topicHistory[session.ID], peakTopicState{at: keep.claimAt, topics: physicalTopics(needed, session.Topics)})
		}
	}
}

func (b *peakBuilder) topicsAt(id int, at time.Duration) []string {
	history := b.topicHistory[id]
	index, found := slices.BinarySearchFunc(history, at, func(state peakTopicState, at time.Duration) int { return cmp.Compare(state.at, at) })
	if !found {
		index--
	}
	return history[max(0, index)].topics
}

func (b *peakBuilder) minuteAt(minute, index, count int, steady time.Duration) time.Duration {
	start := time.Duration(minute) * time.Minute
	span := min(time.Minute, steady-start)
	if start+span == steady {
		span -= min(b.p.settle, span/2)
	}
	return b.p.ramp + start + time.Duration(float64(span)*float64(2*index+1)/float64(2*count))
}

func (b *peakBuilder) addMessage(at time.Duration, publication resolvedPublication, role int) int {
	message := ProfileMessage{At: at, Family: physicalSubjectFamily(publication.subject)}
	if publication.recipientKind == RecipientRole {
		message.Recipients = append(message.Recipients, ProfileRecipients{Kind: RecipientRole, IDs: []int{role}})
	} else if publication.path == publicationDirect {
		id, _ := strconv.Atoi(strings.TrimPrefix(publication.target, harnessdrop.SessionPrefix))
		message.Recipients = append(message.Recipients, ProfileRecipients{Kind: RecipientSession, IDs: []int{id}})
	} else if ids := b.follows[publication.subject]; len(ids) > 0 {
		message.Recipients = append(message.Recipients, ProfileRecipients{Kind: RecipientSession, IDs: ids})
	}
	index := len(b.s.Messages)
	b.s.Messages = append(b.s.Messages, message)
	b.s.resolved.messages = append(b.s.resolved.messages, publication)
	return index
}

func (b *peakBuilder) materialize(steady time.Duration, connected int) error {
	b.prepareTopicHistory()
	for _, session := range b.s.Sessions {
		b.s.resolved.sessionTopics[session.ID] = b.topicsAt(session.ID, 0)
	}
	for i := range b.p.keeps {
		keep := &b.p.keeps[i]
		keep.beforeTopics, keep.afterTopics = b.topicsAt(keep.holder, keep.claimAt-1), b.topicsAt(keep.holder, keep.claimAt)
		request := b.addMessage(keep.at, resolvedPublication{path: publicationKeep, subject: bus.KeptRoleSubject(scheduleRoleID(keep.role)), sender: scheduleSessionID(keep.sender), target: scheduleRoleID(keep.role)}, -1)
		b.addMessage(keep.at, resolvedPublication{path: publicationObserved, subject: bus.LegionWakeTopic, cause: publicationCause{kind: causeMessage, index: request}}, -1)
		b.addMessage(keep.completedBy, resolvedPublication{path: publicationObserved, subject: contracts.LegacyAgentSubject(scheduleSessionID(keep.holder)), sender: scheduleSessionID(keep.sender), target: scheduleRoleID(keep.role), recipientKind: RecipientRole, cause: publicationCause{kind: causeKeepClaim, index: i}}, keep.role)
		for range 2 {
			b.addMessage(keep.completedBy, resolvedPublication{path: publicationObserved, subject: bus.KeptRoleCursorSubject(scheduleRoleID(keep.role)), cause: publicationCause{kind: causeKeepClaim, index: i}}, -1)
		}
	}
	for _, cause := range b.causes {
		if cause.kind == "cohort" || cause.count == 0 {
			continue
		}
		if cause.pinned >= 0 {
			if cause.kind == "ready" || cause.kind == "real-rate" {
				b.addMessage(cause.at, resolvedPublication{path: publicationObserved, subject: cause.subject, cause: publicationCause{kind: causePeriodic}}, -1)
			}
			continue
		}
		type item struct {
			subject        string
			target, sender int
		}
		items := make([]item, 0, cause.count)
		if cause.kind == "webhook" || cause.kind == "dispatch" || cause.kind == "slack" {
			for _, cohort := range b.causes {
				if cohort.kind == "cohort" && cohort.family == cause.family && cohort.event == cause.event && cohort.action == cause.action {
					for range cohort.count {
						items = append(items, item{subject: cohort.subject, target: cohort.target, sender: cohort.sender})
					}
				}
			}
		}
		if len(items) > cause.count {
			return fmt.Errorf("physical schedule: followed %s rows exceed their source", cause.kind)
		}
		for len(items) < cause.count {
			b.serial++
			items = append(items, item{subject: cause.subject, target: b.serial, sender: -1})
		}
		items = peakSpreadItems(items)
		cursor := 0
		for minute, count := range cause.minutes {
			for j := range count {
				at := b.minuteAt(minute, j, count, steady)
				item := items[cursor]
				pub := resolvedPublication{path: publicationTopic, subject: item.subject}
				role := -1
				switch cause.kind {
				case "role":
					chosen := b.s.Roles[cursor%len(b.s.Roles)]
					role = chosen.ID
					pub = resolvedPublication{path: publicationRole, subject: contracts.LegacyAgentSubject(scheduleSessionID(chosen.Session)), sender: scheduleSessionID(b.senders[cursor%len(b.senders)]), target: scheduleRoleID(role), recipientKind: RecipientRole}
				case "direct":
					target := b.directs[cursor%len(b.directs)]
					pub = resolvedPublication{path: publicationDirect, subject: contracts.LegacyAgentSubject(scheduleSessionID(target)), sender: scheduleSessionID(b.senders[cursor%len(b.senders)]), target: scheduleSessionID(target)}
				case "refused":
					pub.path, pub.sender, pub.target = publicationRefused, scheduleSessionID(b.senders[cursor%len(b.senders)]), scheduleRoleID(1000000+cursor)
				case "churn":
					id := b.churn[cursor%len(b.churn)]
					pub.path, pub.subject, pub.cause = publicationObserved, bus.SessionResumeSubject(scheduleSessionID(id)), publicationCause{kind: causeChurn, index: len(b.s.Churn)}
					b.s.Churn = append(b.s.Churn, ProfileChurn{At: at, Session: id})
				case "webhook", "slack":
					route, event := "github", cause.event
					if cause.kind == "slack" {
						route, event = "slack", "event_callback"
						pub.subject = contracts.SlackSubject("TPROFILE", fmt.Sprintf("C%d", item.target), "message")
					} else {
						pub.subject = peakWebhookSubject(cause.event, cause.action, item.target)
					}
					b.serial++
					pub.path, pub.cause = publicationWebhook, publicationCause{kind: causeWebhook, index: len(b.s.Webhooks)}
					b.s.Webhooks = append(b.s.Webhooks, ProfileWebhook{At: at, Route: route, Event: event, recipe: &peakWebhook{action: cause.action, notifying: true, target: item.target, serial: b.serial}})
				case "dispatch":
					pub.path = publicationDispatch
					if item.sender >= 0 {
						pub.sender = scheduleSessionID(item.sender)
					}
				case "state":
					pub.path = publicationState
				case "rate":
					pub.path = publicationRate
				}
				b.addMessage(at, pub, role)
				cursor++
			}
		}
	}
	minutes := int((steady + time.Minute - 1) / time.Minute)
	notifying := make([]int, minutes)
	for _, hook := range b.s.Webhooks {
		if hook.Route == "github" {
			notifying[int((hook.At-b.p.ramp)/time.Minute)]++
		}
	}
	total := 0
	for _, pair := range b.gh {
		total += pair[0]
	}
	maximum := peakNear(b.axes.WebhookDeliveriesPerS.GitHubBusiestMinute.Value)
	if total < maximum || total > minutes*maximum {
		return errors.New("physical schedule: GitHub arrivals cannot realize their sourced busiest minute")
	}
	burstMinute := min(b.config.GitHubBurstMinute, minutes-1)
	arrivalWeights := make([]float64, minutes)
	for i := range arrivalWeights {
		if i != burstMinute {
			arrivalWeights[i] = float64(min(time.Minute, steady-time.Duration(i)*time.Minute))
		}
	}
	remaining := peakAllocate(total-maximum, arrivalWeights)
	remaining[burstMinute] = maximum
	for i := range remaining {
		if remaining[i] > maximum || remaining[i] < notifying[i] {
			return errors.New("physical schedule: notifying GitHub stores exceed the balanced arrival-minute capacity")
		}
		remaining[i] -= notifying[i]
	}
	for _, event := range slices.Sorted(maps.Keys(b.gh)) {
		pair := b.gh[event]
		for _, action := range peakActions(event, false) {
			count := action.count(pair[0] - pair[1])
			weights := make([]float64, minutes)
			for i, left := range remaining {
				weights[i] = float64(left)
			}
			for minute, amount := range peakAllocate(count, weights) {
				remaining[minute] -= amount
				for j := range amount {
					b.serial++
					b.s.Webhooks = append(b.s.Webhooks, ProfileWebhook{At: b.minuteAt(minute, j, amount, steady), Route: "github", Event: event, recipe: &peakWebhook{action: action.name, target: 1, serial: b.serial}})
				}
			}
		}
	}
	for _, left := range remaining {
		if left != 0 {
			return errors.New("physical schedule: GitHub action partition does not conserve its minute totals")
		}
	}
	var slackOriginals []int
	for i, hook := range b.s.Webhooks {
		if hook.Route == "slack" {
			slackOriginals = append(slackOriginals, i)
		}
	}
	extra := b.slackArrivals - b.slack
	if extra < 0 || extra > 3*len(slackOriginals) {
		return errors.New("physical schedule: Slack arrivals need between zero and three retries per original")
	}
	for i, index := range slackOriginals {
		original := &b.s.Webhooks[index]
		count := extra / len(slackOriginals)
		if i < extra%len(slackOriginals) {
			count++
		}
		original.recipe.retries = count
		source := *original
		end := b.s.Duration - min(b.p.settle, (b.s.Duration-source.At)/2)
		for retry := range count {
			b.serial++
			at := source.At + (end-source.At)*time.Duration(retry+1)/time.Duration(count+1)
			b.s.Webhooks = append(b.s.Webhooks, ProfileWebhook{At: at, Route: source.Route, Event: source.Event,
				recipe: &peakWebhook{action: source.recipe.action, target: source.recipe.target, serial: b.serial, retryOf: source.recipe.serial}})
		}
	}
	for i := range connected {
		b.p.connected = append(b.p.connected, peakRoleRequest{at: b.p.ramp + time.Duration(float64(steady)*float64(2*i+1)/float64(2*connected)), role: firstConnectedRole + i, sender: b.senders[i%len(b.senders)]})
	}
	return nil
}

func (b *peakBuilder) prepareRegistrations(steady time.Duration) error {
	interval := b.s.Sessions[0].RegistrationInterval
	total := peakNear(float64(len(b.s.Sessions))*float64(steady)/float64(interval)/float64(b.unit)) * b.unit
	weights := make([]float64, len(b.axes.TopicsPerSession.Value))
	for i, bucket := range b.axes.TopicsPerSession.Value {
		weights[i] = bucket.Share
	}
	counts := peakAllocate(total/b.unit, weights)
	minimum := b.s.Sessions[0].Topics
	for _, session := range b.s.Sessions {
		minimum = min(minimum, session.Topics)
	}
	busyByHolder := map[int][]peakKeep{}
	for _, keep := range b.p.keeps {
		busyByHolder[keep.holder] = append(busyByHolder[keep.holder], keep)
	}
	holderBusy := func(id int, at time.Duration) bool {
		for _, keep := range busyByHolder[id] {
			if at >= keep.exchangeAt && at <= keep.completedBy {
				return true
			}
		}
		return false
	}
	for i, count := range counts {
		topics := peakNear(b.axes.TopicsPerSession.Value[i].Topics)
		count *= b.unit
		if topics == minimum {
			count -= len(b.s.Churn)
		}
		if count < 0 {
			return errors.New("physical schedule: session starts exceed their registration topic bucket")
		}
		var ids []int
		for _, session := range b.s.Sessions {
			if session.Topics == topics {
				ids = append(ids, session.ID)
			}
		}
		if len(ids) == 0 && count > 0 {
			return errors.New("physical schedule: registration histogram has no actual session for its topic bucket")
		}
		ids = peakSpread(ids)
		for j := range count {
			at := b.p.ramp + time.Duration(float64(steady)*float64(2*j+1)/float64(2*count))
			id, found := -1, false
			for shift := range len(ids) {
				candidate := ids[(j+shift)%len(ids)]
				if !holderBusy(candidate, at) {
					id, found = candidate, true
					break
				}
			}
			if !found {
				return fmt.Errorf("physical schedule: no free session in %d-topic bucket at %v outside kept-role completion windows", topics, at)
			}
			b.s.Registrations = append(b.s.Registrations, ProfileRegistration{At: at, Session: id, Topics: topics})
			b.s.resolved.registrationTopics = append(b.s.resolved.registrationTopics, b.topicsAt(id, at))
		}
	}
	questions := peakNear(b.axes.QuestionMapPerS.Value * steady.Seconds())
	for i := range questions {
		b.s.QuestionMaps = append(b.s.QuestionMaps, b.p.ramp+time.Duration(float64(steady)*float64(2*i+1)/float64(2*questions)))
	}
	return nil
}

func (b *peakBuilder) prepareServices() error {
	listener := bus.StreamSubjects()
	github := contracts.GithubFiltersWithoutNamedOnly("notifications.github.*.*")
	b.p.serviceRoles = []peakServiceRole{
		{name: "listener-machine-0", filters: listener, real: true},
		{name: "listener-machine-1", filters: listener, real: true},
		{name: "listener-ci-repairs", filters: []string{"notifications.github.*.*.ci.repair"}, real: true},
		{name: "legion-state-events", filters: []string{"notifications.legion.*.state"}, real: true},
		{name: "dispatch-ci-notifications", filters: []string{"notifications.github.*.*.ci.repair"}, real: true},
		{name: "missing-third-listener", filters: listener},
		{name: "missing-delivery-events", filters: append(slices.Clone(github), "notifications.github.*.*.stream.*.merge_conflict", "notifications.github.*.*.readiness")},
		{name: "missing-delivery-jobs", filters: []string{"notifications.github.*.*.job.>"}},
	}
	for project := 1; project <= b.p.projects; project++ {
		name := fmt.Sprintf("PROFILE%d", project)
		b.p.serviceRoles = append(b.p.serviceRoles,
			peakServiceRole{name: name + "-github", filters: append(contracts.GithubFiltersWithoutNamedOnly(peakRepository), peakRepository+".stream.>")},
			peakServiceRole{name: name + "-dispatch", filters: []string{"notifications.dispatch.issue.>", "notifications.dispatch.project." + name + ".project.updated", "notifications.dispatch.project." + name + ".project.access_changed"}},
			peakServiceRole{name: name + "-wake", filters: []string{bus.LegionWakeTopic}})
	}
	b.p.serviceReaders = map[int]peakServiceReader{}
	for role, source := range b.p.serviceRoles {
		for replica := range b.p.serviceFactor {
			id := len(b.p.serviceReaders)
			b.p.serviceReaders[id] = peakServiceReader{role: role, replica: replica}
			b.s.resolved.serviceFilters[id] = source.filters
		}
	}
	cache := map[string][]int{}
	for i, publication := range b.s.resolved.messages {
		ids, found := cache[publication.subject]
		if !found {
			for _, id := range slices.Sorted(maps.Keys(b.s.resolved.serviceFilters)) {
				if serviceFilterMatches(b.s.resolved.serviceFilters[id], publication.subject) {
					ids = append(ids, id)
				}
			}
			cache[publication.subject] = ids
		}
		if len(ids) > 0 {
			b.s.Messages[i].Recipients = append(b.s.Messages[i].Recipients, ProfileRecipients{Kind: RecipientServiceDurable, IDs: ids})
		}
	}
	return nil
}

func peakInterleave[K comparable](picked []int, kind func(int) K) []int {
	totals, placed := map[K]int{}, map[K]int{}
	for _, index := range picked {
		totals[kind(index)]++
	}
	order, places := make([]int, len(picked)), make([]float64, len(picked))
	for i, index := range picked {
		key := kind(index)
		order[i], places[i] = i, float64(2*placed[key]+1)/float64(2*totals[key])
		placed[key]++
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(places[a], places[b]) })
	for i, from := range order {
		order[i] = picked[from]
	}
	return order
}

func (b *peakBuilder) appendRamp(ramp time.Duration) error {
	steady := b.s.Duration - ramp
	portion := float64(ramp) / float64(2*steady)
	mapTime := func(i, count int) time.Duration {
		return min(ramp-1, time.Duration(math.Sqrt(float64(2*i+1)/float64(2*count))*float64(ramp)))
	}
	pick := func(population int) []int {
		picked := make([]int, peakNear(float64(population)*portion))
		for i := range picked {
			picked[i] = i * population / len(picked)
		}
		return picked
	}
	messages, publications := slices.Clone(b.s.Messages), slices.Clone(b.s.resolved.messages)
	byCause := map[publicationCause][]int{}
	var own []int
	for i, pub := range publications {
		if pub.cause.kind == causeSelf && pub.path != publicationKeep {
			own = append(own, i)
		} else {
			byCause[pub.cause] = append(byCause[pub.cause], i)
		}
	}
	copyMessage := func(index int, at time.Duration, cause publicationCause) {
		message, pub := messages[index], publications[index]
		message.At, pub.cause = at, cause
		b.s.Messages = append(b.s.Messages, message)
		b.s.resolved.messages = append(b.s.resolved.messages, pub)
	}
	type storeKind struct {
		path   publicationPath
		family string
	}
	picked := peakInterleave(pick(len(own)), func(i int) storeKind { return storeKind{publications[own[i]].path, messages[own[i]].Family} })
	for i, source := range picked {
		index := own[source]
		at := mapTime(i, len(picked))
		next := len(b.s.Messages)
		copyMessage(index, at, publicationCause{})
		for _, effect := range byCause[publicationCause{kind: causeMessage, index: index}] {
			copyMessage(effect, at, publicationCause{kind: causeMessage, index: next})
		}
	}
	hooks := slices.Clone(b.s.Webhooks)
	originals, clones := map[int]int{}, map[int]int{}
	for i, hook := range hooks {
		if hook.recipe.retryOf == 0 {
			originals[hook.recipe.serial] = i
		}
	}
	type hookKind struct {
		event, action string
		notifying     bool
	}
	eventOf := func(i int) hookKind {
		recipe := hooks[i].recipe
		return hookKind{event: hooks[i].Event, notifying: recipe.notifying || recipe.retryOf != 0}
	}
	actionOf := func(i int) hookKind {
		kind := eventOf(i)
		kind.action = hooks[i].recipe.action
		return kind
	}
	picked = peakInterleave(peakInterleave(pick(len(hooks)), actionOf), eventOf)
	for i, index := range picked {
		hook := hooks[index]
		effectSource := index
		recipe := *hook.recipe
		recipe.retries = 0
		if recipe.retryOf != 0 {
			if clone, found := clones[recipe.retryOf]; found {
				recipe.retryOf = b.s.Webhooks[clone].recipe.serial
				b.s.Webhooks[clone].recipe.retries++
				effectSource = -1
			} else {
				effectSource = originals[recipe.retryOf]
				recipe = *hooks[effectSource].recipe
				recipe.retries = 0
			}
		}
		b.serial++
		recipe.serial = b.serial
		if recipe.retryOf == 0 {
			clones[hooks[effectSource].recipe.serial] = len(b.s.Webhooks)
		}
		hook.recipe = &recipe
		hook.At = mapTime(i, len(picked))
		next := len(b.s.Webhooks)
		b.s.Webhooks = append(b.s.Webhooks, hook)
		if effectSource >= 0 {
			for _, effect := range byCause[publicationCause{kind: causeWebhook, index: effectSource}] {
				copyMessage(effect, hook.At, publicationCause{kind: causeWebhook, index: next})
			}
		}
	}
	churn := slices.Clone(b.s.Churn)
	count := peakNear(float64(len(churn)) * portion)
	for i := range count {
		index := i * len(churn) / count
		action := churn[index]
		action.At = mapTime(i, count)
		next := len(b.s.Churn)
		b.s.Churn = append(b.s.Churn, action)
		for _, effect := range byCause[publicationCause{kind: causeChurn, index: index}] {
			copyMessage(effect, action.At, publicationCause{kind: causeChurn, index: next})
		}
	}
	registrations := slices.Clone(b.s.Registrations)
	picked = peakInterleave(pick(len(registrations)), func(i int) int { return registrations[i].Topics })
	for i, index := range picked {
		action := registrations[index]
		action.At = mapTime(i, len(picked))
		b.s.Registrations = append(b.s.Registrations, action)
		b.s.resolved.registrationTopics = append(b.s.resolved.registrationTopics, b.topicsAt(action.Session, action.At))
	}
	questions := len(b.s.QuestionMaps)
	count = peakNear(float64(questions) * portion)
	for i := range count {
		b.s.QuestionMaps = append(b.s.QuestionMaps, mapTime(i, count))
	}
	connected := slices.Clone(b.p.connected)
	count = peakNear(float64(len(connected)) * portion)
	for i := range count {
		action := connected[i*len(connected)/count]
		action.at = mapTime(i, count)
		action.role += 1000000
		b.p.connected = append(b.p.connected, action)
	}
	return nil
}

func (b *peakBuilder) sort() {
	order := func(count int, at func(int) time.Duration) ([]int, []int) {
		indices, inverse := make([]int, count), make([]int, count)
		for i := range indices {
			indices[i] = i
		}
		slices.SortStableFunc(indices, func(a, c int) int { return cmp.Compare(at(a), at(c)) })
		for i, old := range indices {
			inverse[old] = i
		}
		return indices, inverse
	}
	hookOrder, hookInverse := order(len(b.s.Webhooks), func(i int) time.Duration { return b.s.Webhooks[i].At })
	hooks := b.s.Webhooks
	b.s.Webhooks = make([]ProfileWebhook, len(hooks))
	for i, old := range hookOrder {
		b.s.Webhooks[i] = hooks[old]
	}
	churnOrder, churnInverse := order(len(b.s.Churn), func(i int) time.Duration { return b.s.Churn[i].At })
	churn := b.s.Churn
	b.s.Churn = make([]ProfileChurn, len(churn))
	for i, old := range churnOrder {
		b.s.Churn[i] = churn[old]
	}
	regOrder, _ := order(len(b.s.Registrations), func(i int) time.Duration { return b.s.Registrations[i].At })
	regs, topics := b.s.Registrations, b.s.resolved.registrationTopics
	b.s.Registrations, b.s.resolved.registrationTopics = make([]ProfileRegistration, len(regs)), make([][]string, len(regs))
	for i, old := range regOrder {
		b.s.Registrations[i], b.s.resolved.registrationTopics[i] = regs[old], topics[old]
	}
	messageOrder, messageInverse := order(len(b.s.Messages), func(i int) time.Duration { return b.s.Messages[i].At })
	messages, publications := b.s.Messages, b.s.resolved.messages
	b.s.Messages, b.s.resolved.messages = make([]ProfileMessage, len(messages)), make([]resolvedPublication, len(messages))
	var state, rate int64
	for i, old := range messageOrder {
		message, pub := messages[old], publications[old]
		switch pub.cause.kind {
		case causeMessage:
			pub.cause.index = messageInverse[pub.cause.index]
		case causeWebhook:
			pub.cause.index = hookInverse[pub.cause.index]
		case causeChurn:
			pub.cause.index = churnInverse[pub.cause.index]
		}
		pub.identity = fmt.Sprintf("profile-%d-%d", b.s.Seed, i)
		if pub.path == publicationState {
			state++
			pub.sequence = state + 1
		}
		if pub.path == publicationRate {
			rate++
			pub.sequence = rate
		}
		if pub.cause.kind != causePeriodic {
			b.p.lastPublication = max(b.p.lastPublication, message.At)
		}
		b.s.Messages[i], b.s.resolved.messages[i] = message, pub
	}
	b.p.stateMessages = state
	b.p.settle = b.s.Duration - b.p.lastPublication
	slices.Sort(b.s.QuestionMaps)
	slices.SortStableFunc(b.p.connected, func(a, c peakRoleRequest) int { return cmp.Compare(a.at, c.at) })
}

func peakGitHubCounts(notifying, total int, notifyingShares, nonnotifyingShares map[string]float64) (map[string]int, map[string]int) {
	events := slices.Sorted(maps.Keys(notifyingShares))
	weights := make([]float64, len(events))
	for i, event := range events {
		weights[i] = notifyingShares[event]
	}
	arrivals, stored := map[string]int{}, map[string]int{}
	for i, count := range peakAllocate(notifying, weights) {
		stored[events[i]], arrivals[events[i]] = count, count
	}
	events = slices.Sorted(maps.Keys(nonnotifyingShares))
	weights = make([]float64, len(events))
	for i, event := range events {
		weights[i] = nonnotifyingShares[event]
	}
	for i, count := range peakAllocate(total-notifying, weights) {
		arrivals[events[i]] += count
	}
	return arrivals, stored
}

type peakAction struct {
	name    string
	index   int
	weights []float64
}

func (a peakAction) count(total int) int { return peakAllocate(total, a.weights)[a.index] }
func peakActions(event string, notifying bool) []peakAction {
	names, weights := []string{"none"}, []float64{1}
	switch event {
	case "check_run":
		names, weights = []string{"completed"}, []float64{545}
		if !notifying {
			names, weights = []string{"completed", "created"}, []float64{8386, 8386}
		}
	case "check_suite":
		names, weights = []string{"completed", "requested"}, []float64{1553, 50}
	case "workflow_run":
		names, weights = []string{"completed", "in_progress", "requested"}, []float64{308, 314, 310}
	case "issue_comment":
		names, weights = []string{"created", "deleted", "edited"}, []float64{62, 8, 3}
	case "issues":
		names, weights = []string{"closed", "edited", "opened"}, []float64{1, 1, 1}
	case "merge_group":
		names, weights = []string{"checks_requested", "destroyed"}, []float64{10, 13}
	case "pull_request":
		names, weights = []string{"closed", "dequeued", "edited", "enqueued", "labeled", "opened", "ready_for_review", "review_requested", "synchronize"}, []float64{16, 12, 158, 8, 3, 8, 1, 2, 74}
	case "pull_request_review":
		names, weights = []string{"dismissed", "edited", "submitted"}, []float64{2, 5, 122}
	case "pull_request_review_comment":
		names = []string{"created"}
	}
	out := make([]peakAction, len(names))
	for i, name := range names {
		out[i] = peakAction{name: name, index: i, weights: weights}
	}
	return out
}

func peakWebhookSubject(event, action string, target int) string {
	switch event {
	case "check_run":
		return fmt.Sprintf("%s.job.%d.completed", peakRepository, target)
	case "workflow_run":
		return fmt.Sprintf("%s.workflow.profile-%d_yaml.%s", peakRepository, target, action)
	case "push":
		return fmt.Sprintf("%s.push.branch.profile-%d", peakRepository, target)
	case "pull_request":
		return fmt.Sprintf("%s.pr.%d", peakRepository, target)
	case "pull_request_review":
		return fmt.Sprintf("%s.pr.%d.review", peakRepository, target)
	case "pull_request_review_comment":
		return fmt.Sprintf("%s.pr.%d.comment", peakRepository, target)
	case "issue_comment":
		return fmt.Sprintf("%s.issue.%d.comment", peakRepository, target)
	case "issues":
		return fmt.Sprintf("%s.issue.%d", peakRepository, target)
	case "merge_group":
		return peakRepository + ".merge_group"
	}
	return ""
}

func profileQuietRateEnvelope(phase string, started, at time.Time, seq int64, previous *time.Time) (listenerwire.Envelope, nats.Header, error) {
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "profile-synthetic", Process: "profile-synthetic-host-" + phase + "/1", StartedAt: started.UTC()}
	envelope, err := githubrateevents.Envelope(identity, githubrateevents.NoneScope(githubrateevents.ProgramDispatch), seq, at, previous, false, nil, nil, nil)
	if err != nil {
		return envelope, nil, err
	}
	header := nats.Header{}
	header.Set("Nats-Msg-Id", envelope.SourceEventID)
	if err := validateProfileQuietRate(envelope, header); err != nil {
		return envelope, nil, err
	}
	return envelope, header, nil
}

func validateProfileQuietRate(envelope listenerwire.Envelope, header nats.Header) error {
	var body githubrateevents.Payload
	if err := json.Unmarshal([]byte(envelope.Payload), &body); err != nil {
		return err
	}
	identity := githubrateevents.Identity{Program: body.Program, Deployment: body.Deployment, Project: body.Project, Process: body.Process, StartedAt: body.ProcessStartedAt}
	id := githubrateevents.MessageID(identity, githubrateevents.NoneScope(githubrateevents.ProgramDispatch), body.Seq)
	if body.Program != githubrateevents.ProgramDispatch || string(body.ScopeKind) != "none" || body.ScopeID != body.Program || body.Project != "" || body.Account != "" || body.AppID != nil || body.InstallationID != nil ||
		body.Deployment != "profile-synthetic" || !strings.HasPrefix(body.Process, "profile-synthetic-host-") || body.ProcessStartedAt.IsZero() || body.ReadAt.Before(body.ProcessStartedAt) || body.Seq < 1 ||
		(body.Seq == 1) != (body.PreviousReadAt == nil) || body.PreviousReadAt != nil && !body.ReadAt.After(*body.PreviousReadAt) || body.Leaving || len(body.Windows) != 0 || len(body.Callers) != 0 || len(body.HoldsSet) != 0 ||
		envelope.Source != body.Program || envelope.Topic != contracts.GithubRateSubject("none", "dispatch", "") || envelope.SourceEventID != id || envelope.DedupeKey != id || header.Get("Nats-Msg-Id") != id {
		return errors.New("profile rate: quiet synthetic producer identity, scope, sequence or header mismatch")
	}
	return nil
}
