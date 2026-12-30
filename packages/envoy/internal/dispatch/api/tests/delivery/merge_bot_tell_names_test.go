//go:build testhooks

package delivery_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedLowerLayer(t *testing.T, database *store.Store, words bool, issues ...string) {
	t.Helper()
	for _, key := range issues {
		apitest.SeedExec(t, database, "the lower layer's issue "+key, `insert into issues(key,project_key,number,title,created_by,rank)
			values($1,split_part($1,'-',1),split_part($1,'-',2)::integer,$1,'{"kind":"user","id":"alice"}','a')`, key)
	}
	if len(issues) == 0 {
		return
	}
	if !words {
		apitest.WriteHead(t, database, "acme/widgets", 41, "lower-head", "open", issues[0])
		return
	}
	seedReadPullRequestOf(t, database, 41, "lower-head", issues...)
}

func seedReadPullRequestOf(t *testing.T, database *store.Store, number int, head string, issues ...string) {
	t.Helper()
	seedReadPullRequest(t, database, "acme/widgets", number, head)
	apitest.SeedExec(t, database, "the issue of the head", `update pull_request_heads set issue_key = $1, attribution_source = 'title'
		where repo = 'acme/widgets' and number = $2`, issues[0], number)
	apitest.SeedExec(t, database, "the issues that the title names", `update delivery_pull_requests set issue_key = $1, attribution_title_keys = $2
		where repo = 'acme/widgets' and number = $3`, issues[0], issues, number)
}

func holdMergeBotComments(t *testing.T) {
	const notReady, unknown = "it was not ready when the merge bot read it again", "this unit failed when tested alone on main. The cause is unknown"
	causes := []struct {
		name, reason, cause, log string
		named                    []int
		says, whole, cut         string
	}{
		{"the layer below", mergebot.LeftLayerBelow, "#41", "", []int{41},
			"the layer it stands on left this staging, and a layer cannot stay in a group without it", "\nLayer below:\n```\n#41\n```", ""},
		{"a wait for a layer", mergebot.LeftNotReady, "waits_for_layer: #41", "", []int{41}, notReady,
			"\nNot ready:\n```\nwaits_for_layer: #41\n```", "\nNot ready:\n```\nwaits_for_layer\n```"},
		{"a line of the merge window", mergebot.LeftNotReady,
			"#2 (P2; approved at 2222222): #2 would add a conflict to #41 (P0; queued) in `pkg/x.go`. #41 merges first: wait for it to merge, then merge main into this branch and resolve the conflict there.", "", []int{41}, notReady,
			"\nNot ready:\n```\n#2 (P2; approved at 2222222): #2 would add a conflict to #41 (P0; queued) in `pkg/x.go`. #41 merges first: wait for it to merge\nthen merge main into this branch and resolve the conflict there.\n```", ""},
		{"an unknown failure", mergebot.LeftUnknown, "the changes of member #41 are truncated or unavailable at the tested head", "", []int{41}, unknown,
			"\nCause details:\n```\nthe changes of member #41 are truncated or unavailable at the tested head\n```", ""},
		{"an unknown failure with its failed tests", mergebot.LeftUnknown, "failed: //pkg:x_test, //pkg:y_test, which #41 changes", "pkg/x.go:3:2: undefined: y", []int{41}, unknown,
			"\nCause details:\n```\nfailed: //pkg:x_test\n//pkg:y_test\nwhich #41 changes\n```", ""},
		{"its own failure, whose log line names another", mergebot.LeftOwnFailure, "//pkg:x_test", "pkg/x.go:3:2: undefined: y, added by #41", []int{},
			"the failed test reads a file that this pull request changes",
			"\nFailed test:\n```\n//pkg:x_test\n```\nLog line:\n```\npkg/x.go:3:2: undefined: y, added by #41\n```", ""},
		{"its own failure in a staging that held it alone", mergebot.LeftOwnFailure, "//pkg:x_test", "", nil,
			"the failed test reads a file that this pull request changes", "\nFailed test:\n```\n//pkg:x_test\n```", "\nFailed test:\n```\n//pkg:x_test\n```"},
		{"failures alone in a staging that held it alone", mergebot.LeftFailedAlone, "//pkg:x_test", "", nil,
			"its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause",
			"\nThe merge bot holds these heads until a head of this unit changes.\nFailed tests:\n```\n//pkg:x_test\n```",
			"\nThe merge bot holds these heads until a head of this unit changes.\nFailed tests:\n```\n//pkg:x_test\n```"},
		{"cancelled work in a staging that held it alone", mergebot.LeftCancelledThrice, "shard (x86-64-3)", "", nil,
			"the staging work was cancelled 3 times", "\nCancelled work:\n```\nshard (x86-64-3)\n```", "\nCancelled work:\n```\nshard (x86-64-3)\n```"},
		{"a conflict in a staging that held it alone", mergebot.LeftConflict, "pkg/x.go", "", nil,
			"it conflicts with main and the pull requests before it in the staging", "\nFiles:\n```\npkg/x.go\n```", "\nFiles:\n```\npkg/x.go\n```"},
		{"its own failure without a log line", mergebot.LeftOwnFailure, "//pkg:x_test", "", []int{},
			"the failed test reads a file that this pull request changes", "\nFailed test:\n```\n//pkg:x_test\n```", ""},
		{"a text whose names nobody stored, as an older build writes it", mergebot.LeftNotReady,
			"#2 is not judged. Not read: the checks of #2 (GET /repos/acme/widgets/pulls/41: 404).", "", nil, notReady,
			"\nNot ready:\n```\n#2 is not judged. Not read: the checks of #2 (GET /repos/acme/widgets/pulls/41: 404).\n```", ""},
		{"no other pull request", mergebot.LeftNotReady, "the merge window did not judge #2: it is a draft", "", []int{}, notReady,
			"\nNot ready:\n```\nthe merge window did not judge #2: it is a draft\n```", ""},
	}
	for _, tc := range []struct {
		name, mode     string
		told, other    string
		limited, words bool
		issues         []string
		known          bool
	}{
		{"of a private project", mergebot.ModeLand, "public", "private", false, true, []string{"OTHER-1"}, false},
		{"of another public project, which only a limited member may not see", mergebot.ModeStage, "public", "public", true, true, []string{"OTHER-1"}, false},
		{"of another public project, told to a private one", mergebot.ModeStage, "private", "public", false, true, []string{"OTHER-1"}, true},
		{"of both projects", mergebot.ModeStage, "public", "public", true, true, []string{"HIDDEN-2", "OTHER-1"}, false},
		{"of the same project", mergebot.ModeStage, "private", "private", true, true, []string{"HIDDEN-2"}, true},
		{"of the same project, its words not read yet", mergebot.ModeStage, "private", "private", true, false, []string{"HIDDEN-2"}, false},
		{"that Dispatch never saw", mergebot.ModeStage, "public", "public", true, false, nil, false},
		{"with everything public and nobody limited", mergebot.ModeStage, "public", "public", false, false, []string{"OTHER-1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			open := tc.told == "public" && tc.other == "public" && !tc.limited
			teller, database, left := newTellerCase(t, tc.mode)
			apitest.SeedExec(t, database, "the told project's visibility", `update projects set visibility = $1 where key = 'HIDDEN'`, tc.told)
			apitest.SeedExec(t, database, "another project", `insert into projects(key,name,default_assignee,visibility,owner) values('OTHER','Other','alice',$1,'alice')`, tc.other)
			if tc.limited {
				apitest.SeedExec(t, database, "a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
			}
			seedReadPullRequestOf(t, database, 2, left.Head, "HIDDEN-1")
			seedLowerLayer(t, database, tc.words, tc.issues...)
			suffix := ""
			if tc.mode == mergebot.ModeStage {
				suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."
			}
			left.Run = 405
			requireBodies := func(cause, head, want string) {
				t.Helper()
				var body, sent string
				if err := database.Pool.QueryRow(t.Context(), `select c.body, e.payload->>'body' from merge_bot_tells t
					join comments c on c.id::text = t.comment_id
					join events e on e.type = 'comment.created' and e.payload->>'id' = t.comment_id
					where t.head = $1`, head).Scan(&body, &sent); err != nil {
					t.Fatal(err)
				}
				if body != want || sent != want {
					t.Errorf("%s: the comment reads\n%q\nits event\n%q\nwant\n%q", cause, body, sent, want)
				}
			}
			for i, cause := range causes {
				left := left
				left.Head, left.Reason, left.Named = strings.Repeat(fmt.Sprintf("%x", i+3), 40), cause.reason, cause.named
				left.Test, left.Detail, left.Log = cause.cause, "", cause.log
				if cause.reason == mergebot.LeftUnknown {
					left.Test, left.Detail = "", cause.cause
				}
				run := "https://github.com/acme/widgets/actions/runs/405"
				if cause.reason == mergebot.LeftConflict {
					run = "none (no commit was built)"
				}
				text := func(rest string) string {
					return fmt.Sprintf("#2 at %s left merge bot staging %s on acme/widgets.\nReason: %s.\nRun: %s%s%s",
						left.Head[:12], left.Staging, cause.says, run, rest, suffix)
				}
				if control, err := api.MergeBotTellBodyForTest(left, tc.mode, false); err != nil || control != text(cause.whole) {
					t.Fatalf("%s: the text with its cause is %q, %v; want %q", cause.name, control, err, text(cause.whole))
				}
				want := text(cause.cut)
				switch {
				case open:
					want = text(cause.whole)
				case cause.named != nil && (len(cause.named) == 0 || tc.known):
					withoutLog, _, _ := strings.Cut(cause.whole, "\nLog line:")
					want = text(withoutLog)
				}
				if told, err := teller.Tell(t.Context(), left); !told || err != nil {
					t.Fatalf("%s: Tell = %t %v", cause.name, told, err)
				}
				requireBodies(cause.name, left.Head, want)
				if !open {
					continue
				}
				apitest.SeedExec(t, database, "the lower layer's project made private", `update projects set visibility = 'private' where key = 'OTHER'`)
				if told, err := teller.Tell(t.Context(), left); told || err != nil {
					t.Fatalf("%s: a second Tell = %t %v", cause.name, told, err)
				}
				requireBodies(cause.name+", standing when its project turns private", left.Head, want)
				apitest.SeedExec(t, database, "the lower layer's project made public again", `update projects set visibility = 'public' where key = 'OTHER'`)
			}
		})
	}
}
