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

// A worker answer that names conflicts but does not match the staging's members, or whose staging
// commit is not its last commit, or that gives a staging commit where no member merged, is refused: the
// bot records no departure and no end from it, and logs the refusal. The staging stays unbuilt, so
// the next step asks the worker again and refuses again, and the stall limit ends a staging whose
// answers stay wrong, with no departure. Here the third member is a stack layer on the second, so
// the worker leaves it out with the second and names only the second: an answer that names the
// layer as a conflict of its own, which would hold its head as a conflict, is refused too, and so
// is an answer in the form of the release before that names no member, that does not give the
// commit of the member before its conflict, or that gives a staging commit, which no worker of the
// release before gives with a conflict. An answer that names no conflict is held to the same form:
// one whose staging commit is not its last commit, or that gives no tree, is refused too.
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
		{"a staging commit that is not its last commit", func(a *conflicts.StageAnswer) { a.SHA = strings.Repeat("f", 40) }},
		{"a staging commit where no member merged", func(a *conflicts.StageAnswer) {
			a.Conflicts = append([]conflicts.StageConflict{{Number: 1, Files: []string{"a.txt"}, FileCount: 1}}, a.Conflicts...)
			a.Commits = nil
		}},
		{"a layer above a conflict named as a conflict", func(a *conflicts.StageAnswer) {
			a.Conflicts = append(a.Conflicts, conflicts.StageConflict{Number: 3, Files: []string{"a.txt"}, FileCount: 1})
		}},
		{"an answer of the release before that names no member", func(a *conflicts.StageAnswer) {
			a.Conflicts, a.Conflict, a.Commits, a.SHA, a.Tree = nil, &conflicts.StageConflict{Number: 9, Files: []string{"a.txt"}, FileCount: 1}, nil, "", ""
		}},
		{"an answer of the release before with no commit of the member before its conflict", func(a *conflicts.StageAnswer) {
			named := a.Conflicts[0]
			a.Conflicts, a.Conflict, a.Commits, a.SHA, a.Tree = nil, &named, nil, "", ""
		}},
		{"an answer of the release before with a staging commit", func(a *conflicts.StageAnswer) {
			named := a.Conflicts[0]
			a.Conflicts, a.Conflict = nil, &named
		}},
		{"an answer with no conflict whose staging commit is not its last commit", func(a *conflicts.StageAnswer) {
			a.Conflicts, a.Conflict = nil, nil
			a.Commits = append(a.Commits, strings.Repeat("d", 40), strings.Repeat("e", 40))
			a.SHA = strings.Repeat("f", 40)
		}},
		{"an answer with no conflict and no tree", func(a *conflicts.StageAnswer) {
			a.Conflicts, a.Conflict = nil, nil
			a.Commits = append(a.Commits, strings.Repeat("d", 40), strings.Repeat("e", 40))
			a.SHA, a.Tree = strings.Repeat("e", 40), ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newConflictSkipRig(t)
			first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
			clash := r.member(t, 2, r.base, "second member, in conflict with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
			layer := r.member(t, 3, clash.Head, "a stack layer on the second member", map[string]string{"b.txt": "third\n"})
			layer.Lower = clash.Number
			r.b.Builder = editedStageAnswer{StagingBuilder: r.worker, edit: tc.edit}

			r.stage(t, first, clash, layer)
			r.step(t)

			all := r.stagings(t)
			if len(all) != 1 || all[0].Verdict != "" || !all[0].EndedAt.IsZero() || all[0].SHA != "" || len(all[0].Members) != 3 {
				t.Fatalf("stagings = %+v; want one staging in flight with no commit and every member; %s", all, r.logs.String())
			}
			if got := r.left(t); len(got) != 0 {
				t.Fatalf("departures = %+v; want none from a refused answer", got)
			}
			if got := strings.Count(r.logs.String(), "does not match the staging members"); got < 2 {
				t.Fatalf("log = %s; want the refusal at each of the two steps", r.logs.String())
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where id=$1`, all[0].ID); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			stalled, found, err := r.s.Staging(t.Context(), conflictSkipRepo, all[0].ID)
			if err != nil || !found || stalled.Verdict != mergebot.StagingStalled || stalled.SHA != "" {
				t.Fatalf("staging after the stall limit = %+v, %t, %v; want it ended stalled with no commit; %s", stalled, found, err, r.logs.String())
			}
			if got := r.left(t); len(got) != 0 {
				t.Fatalf("departures after the stall = %+v; want none", got)
			}
		})
	}
}

// After a refused answer the next step asks the worker again, and a right answer then records the
// build: the members that merge run and the member that does not leaves.
func TestMergeBotStagingBuildsFromTheNextAnswerAfterARefusedOne(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	clash := r.member(t, 2, r.base, "second member, in conflict with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	third := r.member(t, 3, r.base, "third member", map[string]string{"b.txt": "third\n"})
	alone := r.stageAlone(t, first, third)
	r.b.Builder = editedStageAnswer{StagingBuilder: r.worker, edit: func(a *conflicts.StageAnswer) { a.SHA = "" }}

	r.stage(t, first, clash, third)
	if all := r.stagings(t); len(all) != 1 || all[0].SHA != "" || len(r.left(t)) != 0 {
		t.Fatalf("control: stagings = %+v, departures %+v; want the first answer refused", all, r.left(t))
	}
	r.b.Builder = r.worker
	r.step(t)

	r.requireRest(t, []mergebot.Member{first, third}, alone)
	if got, want := r.left(t), []conflictSkipLeft{{2, clash.Head, mergebot.LeftConflict, "a.txt"}}; !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
	}
}

// The staging worker of the release before stops at the first member that does not merge and
// answers with that member alone, the commits of the members before it and no staging commit. The
// bot reads that answer as it did: the staging ends conflict with that member, and the next
// staging takes the others.
func TestMergeBotStagingEndsInConflictOnTheAnswerOfTheReleaseBefore(t *testing.T) {
	r := newConflictSkipRig(t)
	first := r.member(t, 1, r.base, "first member", map[string]string{"a.txt": "ONE\ntwo\nthree\n"})
	clash := r.member(t, 2, r.base, "second member, in conflict with the first", map[string]string{"a.txt": "uno\ntwo\nthree\n"})
	third := r.member(t, 3, r.base, "third member", map[string]string{"b.txt": "third\n"})
	r.b.Builder = editedStageAnswer{StagingBuilder: r.worker, edit: func(a *conflicts.StageAnswer) {
		named := a.Conflicts[0]
		a.Conflicts, a.Conflict, a.Commits, a.SHA = nil, &named, a.Commits[:1], ""
	}}

	r.stage(t, first, clash, third)

	all := r.stagings(t)
	if len(all) == 0 || all[0].Verdict != mergebot.StagingConflict {
		t.Fatalf("stagings = %+v; want the first ended conflict; %s", all, r.logs.String())
	}
	if got, want := r.left(t), []conflictSkipLeft{{2, clash.Head, mergebot.LeftConflict, "a.txt"}}; !slices.Equal(got, want) {
		t.Fatalf("departures = %+v; want %+v", got, want)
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
