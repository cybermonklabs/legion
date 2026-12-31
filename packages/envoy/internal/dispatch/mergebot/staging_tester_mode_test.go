package mergebot

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

type testerModeStore struct {
	StagingStore
	verdict StagingVerdict
	mode    string
}

func (s *testerModeStore) EndStaging(_ context.Context, _ string, _ uuid.UUID, _ int, _ int64, verdict StagingVerdict, _ []StagingLeft, _ [][]int, mode string) (bool, error) {
	s.verdict, s.mode = verdict, mode
	return true, nil
}

// A pass in land mode ends in land mode under either tester, so the landing proves and merges it.
func TestMergeBotAPassInLandModeEndsInLandModeUnderEitherTester(t *testing.T) {
	for _, tc := range []struct {
		tester string
		mode   string
	}{
		{TesterGitHub, ModeLand},
		{TesterBuild, ModeLand},
	} {
		t.Run(tc.tester, func(t *testing.T) {
			s := Staging{Repo: "acme/widgets", Tester: tc.tester, StartedMode: ModeLand}
			store := &testerModeStore{}
			bot := Bot{Stagings: store, Modes: Modes{s.Repo: ModeLand}}
			if _, err := bot.endStaging(t.Context(), s, 1, 0, StagingPassed, nil, nil); err != nil {
				t.Fatal(err)
			}
			if store.mode != tc.mode || store.verdict != StagingPassed {
				t.Fatalf("saved verdict %q in mode %q, want pass in mode %q", store.verdict, store.mode, tc.mode)
			}
		})
	}
}
