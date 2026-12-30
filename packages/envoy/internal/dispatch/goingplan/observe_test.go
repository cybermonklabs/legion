package goingplan

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func checkE3ObservedItem(t *testing.T, got Observation, item, issue string, fields []string) {
	t.Helper()
	gotFields := slices.Clone(got.Fields)
	slices.Sort(gotFields)
	if got.Item != item || got.Issue != issue || !slices.Equal(gotFields, fields) {
		t.Fatalf("observation identifies %s/%s %v; want %s/%s %v", got.Item, got.Issue, got.Fields, item, issue, fields)
	}
}

func TestE3ObserveFollowerResponses(t *testing.T) {
	t.Parallel()
	type followersRead struct {
		Followers []model.AskFollower `json:"followers"`
	}
	for _, tc := range []struct {
		tool, before, after string
		following           bool
	}{
		{"dispatch_follow", `{"following":false}`, `{"following":true}`, false},
		{"dispatch_unfollow", `{"following":true}`, `{"following":false}`, true},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			found := e3ReadFixtures()
			followers := []model.AskFollower{{SessionID: "1fded2be-c9f2-451d-8e5c-c4a1ffcf89bf"}}
			if tc.following {
				followers = append(followers, model.AskFollower{SessionID: e3Session})
			}
			found[e3ReadKey{"ask_followers", e3AskID}] = followersRead{Followers: followers}
			shown, err := Observe(e3Context(t), newE3Lookups(t, found), e3Row(tc.tool, `{"ask":"ab12cd34"}`))
			if err != nil {
				t.Fatal(err)
			}
			checkE3ObservedItem(t, shown, e3AskID, "DSP-17", []string{"following"})
			checkE3JSON(t, "before", shown.Before, tc.before)
			checkE3JSON(t, "after", shown.After, tc.after)
		})
	}
}
