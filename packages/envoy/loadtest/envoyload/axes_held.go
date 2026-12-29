package envoyload

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	raisedMultipliers  = []float64{10, 5, 4, 3, 2, 1.5, 1.25, 1.1}
	loweredMultipliers = []float64{0.1, 0.25, 0.5, 0.75, 0.9}
)

func checkAxesHeld(run *EffectiveRun) error {
	for i, phase := range run.Phases {
		axes := maps.Clone(run.Run.Phases[i].Axes)
		maps.DeleteFunc(axes, func(_ string, factor float64) bool { return factor == 0 || factor == 1 })
		if len(axes) == 0 {
			continue
		}
		held := func(profile ResolvedProfile) error {
			schedule, err := buildRampedSchedule(profile, run.Run.Seed, phase.Ramp, cmp.Or(phase.StepDuration, phase.Duration))
			if err != nil {
				return err
			}
			if issues := plannedIssues(profile, schedule, phase.Ramp); len(issues) > 0 {
				return errors.New(strings.Join(issues, "; "))
			}
			return nil
		}
		for _, profile := range phase.Profiles {
			err := held(profile)
			if err == nil {
				continue
			}
			err = fmt.Errorf("phase %s: the multipliers %v at scale %s move another axis or miss their own: %w", phase.Name, axes, profile.Scale, err)
			if len(axes) > 1 {
				return err
			}
			for axis, factor := range axes {
				err = fmt.Errorf("%w; %s", err, furthestHeld(profile, axis, factor, held))
			}
			return err
		}
	}
	return nil
}

func furthestHeld(profile ResolvedProfile, axis string, asked float64, held func(ResolvedProfile) error) string {
	tried, furthest := raisedMultipliers, "largest"
	beyond := func(factor float64) bool { return factor > max(asked, 2) }
	if asked < 1 {
		tried, furthest = loweredMultipliers, "smallest"
		beyond = func(factor float64) bool { return factor < asked }
	}
	pf, err := CommittedProfiles()
	if err != nil {
		return err.Error()
	}
	for _, factor := range tried {
		if beyond(factor) {
			continue
		}
		candidate, err := ResolveProfile(pf, profile.Version, profile.Scale, map[string]float64{axis: factor})
		if err == nil && held(candidate) == nil {
			return fmt.Sprintf("%g is the %s multiplier tried of %s that holds every axis", factor, furthest, axis)
		}
	}
	return fmt.Sprintf("no multiplier tried of %s holds every axis", axis)
}

func plannedIssues(profile ResolvedProfile, schedule Schedule, ramp time.Duration) []string {
	steady := schedule.Duration - ramp
	stored := 0
	const families = "stored_per_s_by_family"
	rates := map[string]float64{}
	for _, message := range schedule.Messages {
		if message.At >= ramp {
			stored++
			rates[message.Family] += 1 / steady.Seconds()
		}
	}
	actions := loadActions(&EventContext{}, schedule, ScheduleRunOptions{profileReads: func(int) bool { return false }})
	planned := stepLoad(ScheduleKept{actions: actions, timings: make([]loadTiming, len(actions))}, ramp, schedule.Duration, map[string]LoadCounts{
		"live_sessions": {Planned: float64(len(schedule.Sessions))},
		"roles_held":    {Planned: float64(len(schedule.Roles))},
	}, nil).Steady
	asked := (owedStep{profile: profile, duration: steady}).plannedAxes(float64(stored))
	var issues issueList
	for _, axis := range slices.Sorted(maps.Keys(asked)) {
		if !nearOwed(planned[axis].Planned, asked[axis]) {
			issues.addf("the schedule plans %.6g of %s, and the profile asks for %.6g", planned[axis].Planned, axis, asked[axis])
		}
	}
	for _, d := range axisDiffers(map[string]map[string]float64{families: rates}, profileComponents(profile.Axes), families, 1, offeredTolerance, offeredSlack(families, steady)) {
		issues.addf("the schedule stores %s", d)
	}
	return issues
}
