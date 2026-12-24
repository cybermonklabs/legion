package mergebotstore_test

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestUnclassifiedEndingsSaveRecipientsBesideTheStagedClaims(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct {
		name string
		end  func(t *testing.T, s *mergebotstore.Store, st mergebot.Staging, issues map[int]string) (bool, error)
	}{
		{"unknown", func(t *testing.T, s *mergebotstore.Store, st mergebot.Staging, issues map[int]string) (bool, error) {
			return s.EndUnknownStaging(t.Context(), st.Repo, st.ID, 0, 0, "unknown cause", mergebot.ModeStage, issues)
		}},
		{"stalled", func(t *testing.T, s *mergebotstore.Store, st mergebot.Staging, issues map[int]string) (bool, error) {
			return s.EndStalledStaging(t.Context(), st.Repo, st.ID, st.Progress(), "worker unavailable", mergebot.ModeStage, issues)
		}},
	} {
		for _, tc := range []struct {
			name   string
			issues map[int]string
			saved  map[string]string
			told   map[int]string
		}{
			// Member 1 was relinked and member 2 cleared at the staged head; member 3 kept its claim.
			{"replaced", map[int]string{1: "NEXT-1", 2: ""}, map[string]string{"1": "NEXT-1", "2": ""}, map[int]string{1: "NEXT-1", 2: "", 3: "TEST-3"}},
			{"none", nil, map[string]string{}, map[int]string{1: "TEST-1", 2: "TEST-2", 3: "TEST-3"}},
		} {
			t.Run(ending.name+"_"+tc.name, func(t *testing.T) {
				t.Parallel()
				s, p := openStore(t)
				claim := func(issue string) mergewindow.DeliveryRank {
					return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue}
				}
				st := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", StartedMode: mergebot.ModeStage, Members: []mergebot.Member{
					{Number: 1, Head: "head-1", Rank: claim("TEST-1")},
					{Number: 2, Head: "head-2", Rank: claim("TEST-2")},
					{Number: 3, Head: "head-3", Rank: claim("TEST-3")},
				}}
				if ok, err := s.StartStaging(t.Context(), st, nil); !ok || err != nil {
					t.Fatalf("StartStaging = %v, %v", ok, err)
				}
				var staged string
				if err := p.QueryRow(t.Context(), `select members::text from merge_bot_stagings where id=$1`, st.ID).Scan(&staged); err != nil {
					t.Fatal(err)
				}
				if ok, err := ending.end(t, s, st, tc.issues); !ok || err != nil {
					t.Fatalf("%s ending = %v, %v", ending.name, ok, err)
				}

				notices, err := s.UntoldLeft(t.Context(), st.Repo, 10)
				if err != nil {
					t.Fatal(err)
				}
				told := map[int]string{}
				for _, n := range notices {
					told[n.Number] = n.IssueKey
				}
				if !maps.Equal(told, tc.told) {
					t.Fatalf("notice recipients = %v; want %v", told, tc.told)
				}
				var members string
				if err := p.QueryRow(t.Context(), `select members::text from merge_bot_stagings where id=$1`, st.ID).Scan(&members); err != nil {
					t.Fatal(err)
				}
				if members != staged {
					t.Fatalf("the ending rewrote the staged members to %s; staged %s", members, staged)
				}
				var saved map[string]string
				if err := p.QueryRow(t.Context(), `select departure_issues from merge_bot_stagings where id=$1`, st.ID).Scan(&saved); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(saved, tc.saved) {
					t.Fatalf("saved recipients = %v; want %v", saved, tc.saved)
				}
			})
		}
	}
}
