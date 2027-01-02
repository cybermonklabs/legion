package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type editedStageAnswer struct {
	mergebot.StagingBuilder
	edit func(*conflicts.StageAnswer)
}

func (w editedStageAnswer) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	answer, err := w.StagingBuilder.Stage(ctx, req)
	if err == nil && !req.Push {
		w.edit(&answer)
	}
	return answer, err
}

// A worker answer that names conflicts but does not match the staging's members is refused: the
// bot records no departure and no end from it, and logs the refusal. The staging stays unbuilt, so
// the next step asks the worker again, and the stall limit ends a staging whose answers stay wrong.
func TestMergeBotStagingRecordsNothingFromAConflictAnswerThatDoesNotMatchItsMembers(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*conflicts.StageAnswer)
	}{
		{"a commit missing", func(a *conflicts.StageAnswer) { a.Commits = a.Commits[:len(a.Commits)-1] }},
		{"a conflict of no member", func(a *conflicts.StageAnswer) {
			a.Conflicts = append(a.Conflicts, conflicts.StageConflict{Number: 9, Files: []string{"a.txt"}, FileCount: 1})
		}},
		{"no commit ID", func(a *conflicts.StageAnswer) { a.SHA = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newConflictSkipRig(t)
			first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
			clash := r.member(t, 2, r.base, "second member, in conflict with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
			third := r.member(t, 3, r.base, "third member", map[string]string{"b.txt": "third\n"})
			r.b.Builder = editedStageAnswer{StagingBuilder: r.worker, edit: tc.edit}

			r.stage(t, first, clash, third)

			all := r.stagings(t)
			if len(all) != 1 || all[0].Verdict != "" || !all[0].EndedAt.IsZero() || all[0].SHA != "" || len(all[0].Members) != 3 {
				t.Fatalf("stagings = %+v; want one staging in flight with no commit and every member; %s", all, r.logs.String())
			}
			if got := r.left(t); len(got) != 0 {
				t.Fatalf("departures = %+v; want none from a refused answer", got)
			}
			if !strings.Contains(r.logs.String(), "does not match the staging members") {
				t.Fatalf("log = %s; want the refusal", r.logs.String())
			}
		})
	}
}

// The departure of a member that does not merge keeps the worker's file list as a list, so a file
// name that holds ", " stays one name, and keeps the number of files in conflict, which is more
// than the worker names when the list is too long for its answer.
func TestMergeBotStagingKeepsTheConflictFilesAndTheirCount(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	clash := r.member(t, 2, r.base, "second member, in conflict with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	third := r.member(t, 3, r.base, "third member", map[string]string{"b.txt": "third\n"})
	files := []string{"a, b.txt", "a.txt"}
	r.b.Builder = editedStageAnswer{StagingBuilder: r.worker, edit: func(a *conflicts.StageAnswer) {
		for i := range a.Conflicts {
			a.Conflicts[i].Files, a.Conflicts[i].FileCount = files, 102
		}
	}}
	alone := r.stageAlone(t, first, third)

	r.stage(t, first, clash, third)

	r.requireRest(t, []mergebot.Member{first, third}, alone)
	var got []string
	var count *int
	if err := r.p.QueryRow(t.Context(), `select files,file_count from merge_bot_staging_left where repo=$1 and number=2`, conflictSkipRepo).Scan(&got, &count); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, files) || count == nil || *count != 102 {
		t.Fatalf("departure files %q of %v; want %q of 102", got, count, files)
	}
}
