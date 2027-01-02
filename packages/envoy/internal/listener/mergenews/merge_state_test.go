package mergenews

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/listener/mergenewstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

func TestMergeStateSubscribersAreTheSessionsThatNameThePullRequest(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	pr6058 := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	for session, topics := range map[string][]string{
		"ses_owner":   {"notifications.github.cybermonklabs.legion.pr.6058.>"},
		"ses_kind":    {"notifications.github.cybermonklabs.legion.pr.6058.merge_state"},
		"ses_monitor": {"notifications.github.>", "notifications.github.cybermonklabs.legion.pr.>"},
		"ses_checks":  {"notifications.github.cybermonklabs.legion.pr.6058.checks"},
		"ses_other":   {"notifications.github.cybermonklabs.legion.pr.4206.*"},
	} {
		mergenewstest.StoreSessionList(t, client, session, topics...)
	}
	subs := followsOf(t, client, ghrename.Renames{})
	if got, want := followersOf(t, subs, pr6058).Sessions(pr6058), []string{"ses_kind", "ses_owner"}; !slices.Equal(got, want) {
		t.Fatalf("sessions of #6058 %v, want %v", got, want)
	}
	monitored := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6204"}
	if got := followersOf(t, subs, monitored).Sessions(monitored); got != nil {
		t.Fatalf("#6204, which only a monitor covers, has sessions %v", got)
	}
	subscriptions, err := followersOf(t, subs).Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, s := range subscriptions {
		got[s.Number] = s.Sessions
	}
	if len(got) != 2 || !slices.Equal(got["6058"], []string{"ses_kind", "ses_owner"}) || !slices.Equal(got["4206"], []string{"ses_other"}) {
		t.Fatalf("subscriptions %v, want #6058's two sessions and #4206's one", got)
	}
}
