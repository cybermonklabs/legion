package native_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	followingSession = "01a26e9a-b797-72b3-8352-969bd99d0353"
	otherSession     = "01a269d1-ccba-72db-95cc-fcf82b088ba4"
	subagentOfOther  = "notifications.agent.subagent~MDFhMjY5ZDEtY2NiYS03MmRiLTk1Y2MtZmNmODJiMDg4YmE0~GroundRights"
	subagentOfOwn    = "notifications.agent.subagent~MDFhMjZlOWEtYjc5Ny03MmIzLTgzNTItOTY5YmQ5OWQwMzUz~GroundRights"
)

var followCases = map[native.Refusal][]string{
	{}: {
		"notifications.>",
		"notifications.*.issue.>",
		"notifications.dispatch.issue.DEMO.DEMO-1.>",
		"notifications.dispatch.issue.DEMO-1.>",
		"notifications.dispatch.>",
		"notifications.github.example.app.>",
		"notifications.github.example.app.pr.12.checks",
		"notifications.github.example.app.*.ci",
		"notifications.github.*.*.merge_state.>",
		"notifications.github.>",
		"notifications.slack.C1.>",
		"notifications.team.research",
	},
	{Kind: native.Direct}: {
		"notifications.agent." + followingSession,
		"notifications.agent.DEMO." + followingSession,
		"notifications.agent._." + followingSession,
		"notifications.agent.*." + followingSession,
		"notifications.envoy.notice.DEMO." + followingSession,
		"notifications.envoy.notice.*." + followingSession,
		"notifications.dispatch.agent._." + followingSession,
		"notifications.dispatch.agent.*." + followingSession,
		"notifications.envoy.brokerwake." + followingSession,
		"notifications.github._._.merge_state." + followingSession + ".>",
		"notifications.github._._.merge_state." + followingSession + ".example.app.12",
		subagentOfOwn,
		strings.Replace(subagentOfOwn, ".agent.", ".agent.DEMO.", 1),
	},
	{Kind: native.NothingToday, Reason: native.SessionTopicReasonNotATopic}: {
		"",
		"envoy.live.session.x",
		"notifications.example.a..b",
		"notifications.dispatch.>.x",
		"notifications.a b",
	},
	{Kind: native.NothingToday, Reason: native.SessionTopicReasonRawCi}: {
		"notifications.ci.>",
		"notifications.ci.example.app.12",
	},
	{Kind: native.OnlyOldPath, Reason: native.SessionTopicReasonCiNotYet}: {
		"notifications.github.example.app.ci.>",
		"notifications.github.example.app.ci.failed",
		"notifications.github.example.*.ci.>",
		"notifications.github.*.*.ci.>",
	},
	{Kind: native.NothingToday, Reason: native.SessionTopicReasonNameOfAnotherSession}: {
		"notifications.agent." + otherSession,
		"notifications.agent.DEMO." + otherSession,
		"notifications.agent._." + otherSession,
		"notifications.agent.*." + otherSession,
		subagentOfOther,
		strings.TrimSuffix(subagentOfOwn, "GroundRights"),
		strings.Replace(subagentOfOwn, "~MDF", "~=DF", 1),
		subagentOfOwn + "+",
	},
	{Kind: native.NothingToday, Reason: native.SessionTopicReasonPrivateLane}: {
		"notifications.agent.>",
		"notifications.agent.*",
		"notifications.agent.*.*",
		"notifications.agent.DEMO.*",
		"notifications.agent.demo.session." + followingSession,
		"notifications.role.reviewer",
		"notifications.role.DEMO.reviewer",
		"notifications.role.>",
		"notifications.legion.DEMO.DEMO-1",
		"notifications.legion.*.controller",
		"notifications.legion.DEMO.x.controller",
		"notifications.legion.>",
		"notifications.envoy.>",
		"notifications.envoy.notice.>",
		"notifications.envoy.notice.DEMO." + otherSession,
		"notifications.envoy.notice.demo." + followingSession,
		"notifications.envoy.list." + followingSession,
		"notifications.envoy.kept.role.DEMO.reviewer",
		"notifications.envoy.exceptions.notifications.agent." + otherSession,
		"notifications.envoy.brokerwake." + otherSession,
	},
	{Kind: native.OnlyOldPath, Reason: native.SessionTopicReasonPrivateLane}: {
		"notifications.envoy.github_rate.example._",
		"notifications.envoy.github_rate.>",
	},
}

var carriedAndStillForNobody = map[string]string{
	"notifications.legion.DEMO.controller":                                      native.SessionTopicReasonPrivateLane,
	"notifications.dispatch.iss*":                                               native.SessionTopicReasonNotATopic,
	"notifications.dispatch.agent.DEMO." + otherSession:                         native.SessionTopicReasonPrivateLane,
	"notifications.dispatch.agent.>":                                            native.SessionTopicReasonPrivateLane,
	"notifications.github._._.merge_state." + otherSession + ".example.app.12":  native.SessionTopicReasonPrivateLane,
	"notifications.github._._.merge_state.>":                                    native.SessionTopicReasonPrivateLane,
	"notifications.github._._.merge_state." + followingSession + ".example.app": native.SessionTopicReasonPrivateLane,
}

func TestTheNativePathTakesATopicOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	for want, topics := range followCases {
		for _, topic := range topics {
			if got := native.FollowRefusal(followingSession, topic); got != want {
				t.Errorf("FollowRefusal(%q) = %+v, want %+v", topic, got, want)
			}
		}
	}
	for topic, reason := range carriedAndStillForNobody {
		if got, want := native.FollowRefusal(followingSession, topic), (native.Refusal{Kind: native.NothingToday, Reason: reason}); got != want {
			t.Errorf("FollowRefusal(%q) = %+v, want %+v", topic, got, want)
		}
	}
	for _, wild := range []string{"*", ">", ""} {
		if got := native.FollowRefusal(wild, "notifications.agent."+wild); got.Kind == native.Taken || got.Kind == native.Direct {
			t.Errorf("a session id %q makes every session's lane its own", wild)
		}
	}
}

func servedByTheListener(topic string, roles []string) bool {
	overlaps := func(subject string) bool {
		return bus.SubjectContains(subject, topic) || bus.SubjectContains(topic, subject)
	}
	return bus.CanFilterOn(topic) &&
		slices.ContainsFunc(bus.StreamCarriedSubjects(), overlaps) &&
		!bus.ReachesPrivateStreamSubject(followingSession, topic, roles)
}

func TestARefusedTopicBringsNothingTodayExactlyWhereItIsSaidTo(t *testing.T) {
	t.Parallel()
	controller := []string{contracts.ControllerRoleToken("DEMO")}
	for refusal, topics := range followCases {
		if refusal.Kind == native.Taken || refusal.Kind == native.Direct {
			continue
		}
		for _, topic := range topics {
			if served := servedByTheListener(topic, controller); served != (refusal.Kind == native.OnlyOldPath) {
				t.Errorf("%q is refused as %+v, and the listener serves it: %t", topic, refusal, served)
			}
		}
	}
	for topic := range carriedAndStillForNobody {
		if !servedByTheListener(topic, controller) {
			t.Errorf("%q needs no exception: the listener serves it to nobody", topic)
		}
	}
}
