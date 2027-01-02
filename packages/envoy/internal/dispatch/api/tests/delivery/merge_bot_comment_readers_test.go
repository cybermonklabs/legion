//go:build testhooks

package delivery_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedIssues(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		apitest.SeedExec(t, database, "the issue "+key, `insert into issues(key,project_key,number,title,created_by,rank)
			values($1,split_part($1,'-',1),split_part($1,'-',2)::integer,$1,'{"kind":"user","id":"alice"}','a')`, key)
	}
}

func commentOfTell(t *testing.T, database *store.Store, head string) string {
	t.Helper()
	var body, sent string
	if err := database.Pool.QueryRow(t.Context(), `select c.body, e.payload->>'body' from merge_bot_tells t
		join comments c on c.id::text = t.comment_id
		join events e on e.type = 'comment.created' and e.payload->>'id' = t.comment_id
		where t.head = $1`, head).Scan(&body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent != body {
		t.Errorf("the comment reads\n%q\nand its event\n%q", body, sent)
	}
	return body
}

// TestAMergeBotCommentSaysOnlyWhatEveryReaderOfItsIssueMaySee has the merge bot tell an issue of pull request #2 each
// cause that can name another, #41, or an issue that lends #2 its rank. The comment is stored once for every reader of the
// issue. So where one of them may not see #41's issue, or nobody knows whom the cause names, it gives the reason alone,
// and an issue that not each of them sees lends its rank without its key. It does so too where #2 itself names an issue that
// one of them does not see. It gives a log line to none of them. Where each of them sees every project, it gives all of it,
// and keeps its words when that ends.
func TestAMergeBotCommentSaysOnlyWhatEveryReaderOfItsIssueMaySee(t *testing.T) {
	t.Parallel()
	const notReady, unknown = "it was not ready when the merge bot read it again", "this unit failed when tested alone on main. The cause is unknown"
	const lent = "#2 (HIDDEN-1 at board rank V, inheriting the rank of OTHER-9 at board rank A, which waits on it through blocked_by; approved) is a draft"
	const lentByNobody = "#2 (HIDDEN-1 at board rank V, inheriting a higher rank from an unfinished issue that waits on it through blocked_by; approved) is a draft"
	causes := []struct {
		name, reason, cause, log string
		named                    []int
		says, whole, cut         string
	}{
		{"the layer below", mergebot.LeftLayerBelow, "#41", "", []int{41},
			"the layer it stands on left this staging, and a layer cannot stay in a group without it", "\nLayer below:\n```\n#41\n```", ""},
		{"a wait for a layer", mergebot.LeftNotReady, "waits_for_layer: #41", "", []int{41}, notReady,
			"\nNot ready:\n```\nwaits_for_layer: #41\n```", "\nNot ready:\n```\nwaits_for_layer\n```"},
		{"a line of the merge window", mergebot.LeftNotReady, "#2 would add a conflict to #41 in `pkg/x.go`.", "", []int{41}, notReady,
			"\nNot ready:\n```\n#2 would add a conflict to #41 in `pkg/x.go`.\n```", ""},
		{"an unknown failure", mergebot.LeftUnknown, "the changes of member #41 are truncated", "", []int{41}, unknown,
			"\nCause details:\n```\nthe changes of member #41 are truncated\n```", ""},
		{"a stalled staging", mergebot.LeftStalled, "#41 has no run", "", []int{41}, "this staging ended without a result that lets it merge",
			"\nCause details:\n```\n#41 has no run\n```", ""},
		{"its own failure, whose log line names another", mergebot.LeftOwnFailure, "//pkg:x_test", "undefined: y, added by #41", []int{},
			"the failed test reads a file that this pull request changes",
			"\nFailed test:\n```\n//pkg:x_test\n```\nLog line:\n```\nundefined: y, added by #41\n```", ""},
		{"a text whose names nobody stored", mergebot.LeftNotReady, "#2 is not judged: 404 of pulls/41", "", nil, notReady,
			"\nNot ready:\n```\n#2 is not judged: 404 of pulls/41\n```", ""},
		{"a check of its own issue", mergebot.LeftCheckNotProven, "c-exact", "", nil,
			"the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass",
			"\nThe merge bot holds this head until it changes.\nCheck:\n```\nc-exact\n```",
			"\nThe merge bot holds this head until it changes.\nCheck:\n```\nc-exact\n```"},
		{"no other pull request", mergebot.LeftNotReady, "#2 is a draft", "", []int{}, notReady, "\nNot ready:\n```\n#2 is a draft\n```", ""},
	}
	for _, tc := range []struct {
		name, told, other, third string
		limited, known           bool
		issue                    string
	}{
		{"of a private project", "public", "private", "public", false, false, "OTHER-1"},
		{"of another public project, which a limited member may not see", "public", "public", "public", true, false, "OTHER-1"},
		{"of another public project, while a third one is private", "private", "public", "private", false, true, "OTHER-1"},
		{"of the same project", "private", "private", "public", true, true, "HIDDEN-2"},
		{"that Dispatch never saw", "public", "public", "public", true, false, ""},
		{"with everything public and nobody limited", "public", "public", "public", false, false, "OTHER-1"},
		{"told to the readers of the only private project", "private", "public", "public", false, false, "OTHER-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			open := tc.other == "public" && tc.third == "public" && !tc.limited
			teller, database, left := newTellerCase(t, mergebot.ModeLand)
			apitest.SeedExec(t, database, "the told project's visibility", `update projects set visibility = $1 where key = 'HIDDEN'`, tc.told)
			apitest.SeedExec(t, database, "another project", `insert into projects(key,name,default_assignee,visibility,owner) values('OTHER','Other','alice',$1,'alice'),('THIRD','Third','alice',$2,'alice')`, tc.other, tc.third)
			if tc.limited {
				apitest.SeedExec(t, database, "a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
			}
			seedIssues(t, database, "HIDDEN-2", "OTHER-1", "OTHER-9")
			apitest.WriteHead(t, database, "acme/widgets", 2, left.Head, "open", "HIDDEN-1")
			if tc.issue != "" {
				apitest.WriteHead(t, database, "acme/widgets", 41, "lower-head", "open", tc.issue)
			}
			left.Run = 405
			tell := func(name string, left mergebot.StagingLeft, want string) {
				t.Helper()
				if told, err := teller.Tell(t.Context(), left); !told || err != nil {
					t.Fatalf("%s: Tell = %t %v", name, told, err)
				}
				if body := commentOfTell(t, database, left.Head); body != want {
					t.Errorf("%s: the comment reads\n%q\nwant\n%q", name, body, want)
				}
			}
			text := func(left mergebot.StagingLeft, says, rest string) string {
				return fmt.Sprintf("#2 at %s left merge bot staging %s on acme/widgets.\nReason: %s.\nRun: https://github.com/acme/widgets/actions/runs/405%s",
					left.Head[:12], left.Staging, says, rest)
			}
			for i, cause := range causes {
				left := left
				left.Head, left.Reason, left.Named = strings.Repeat(fmt.Sprintf("%x", i+3), 40), cause.reason, cause.named
				left.Test, left.Detail, left.Log = cause.cause, "", cause.log
				if cause.reason == mergebot.LeftUnknown || cause.reason == mergebot.LeftStalled {
					left.Test, left.Detail = "", cause.cause
				}
				want := text(left, cause.says, cause.cut)
				switch {
				case open:
					want = text(left, cause.says, cause.whole)
				case cause.named != nil && (len(cause.named) == 0 || tc.known):
					withoutLog, _, _ := strings.Cut(cause.whole, "\nLog line:")
					want = text(left, cause.says, withoutLog)
				}
				tell(cause.name, left, want)
				if !open {
					continue
				}
				apitest.SeedExec(t, database, "the other project made private", `update projects set visibility = 'private' where key = 'OTHER'`)
				if told, err := teller.Tell(t.Context(), left); told || err != nil {
					t.Fatalf("%s: a second Tell = %t %v", cause.name, told, err)
				}
				if body := commentOfTell(t, database, left.Head); body != want {
					t.Errorf("%s: once a project turned private the comment reads\n%q\nwant\n%q", cause.name, body, want)
				}
				apitest.SeedExec(t, database, "the other project made public again", `update projects set visibility = 'public' where key = 'OTHER'`)
			}
			left.Head, left.Reason, left.Named, left.Test = strings.Repeat("f", 40), mergebot.LeftNotReady, []int{}, lent
			lender := lentByNobody
			if open || tc.other == "public" && !tc.limited {
				lender = lent
			}
			tell("an issue that lends its rank", left, text(left, notReady, "\nNot ready:\n```\n"+strings.ReplaceAll(lender, ", ", "\n")+"\n```"))
			apitest.SeedExec(t, database, "a title that names an issue of the other project", `update pull_request_heads set title = 'after OTHER-1' where number = 2`)
			left.Head, left.Test = strings.Repeat("e", 40), "#2 is a draft"
			draft := ""
			if tc.other == "public" && !tc.limited {
				draft = "\nNot ready:\n```\n#2 is a draft\n```"
			}
			tell("a pull request whose title names another issue", left, text(left, notReady, draft))
		})
	}
}

// TestAMergeBotCommentSaysTheTestOfAStagingThatItsReadersSee tells departures whose text is the name of a test, a file or
// a job. Nobody records whom such a name concerns, so it stands for each pull request of the staging, and the comment gives
// it where every reader of the issue sees each of them. It gives none that holds the key of an issue that one of them
// does not see, or a pull request outside the staging.
func TestAMergeBotCommentSaysTheTestOfAStagingThatItsReadersSee(t *testing.T) {
	t.Parallel()
	const own, hidden, otherPublic, unseen, failed = 41, 7007, 42, 4242, "//pkg:x_test"
	teller, database, left := newTellerCase(t, mergebot.ModeLand)
	apitest.SeedExec(t, database, "the issue's project public", `update projects set visibility = 'public' where key = 'HIDDEN'`)
	apitest.SeedExec(t, database, "another public project and the one private project", `insert into projects(key,name,default_assignee,visibility,owner)
		values('OTHER','Other','alice','public','alice'),('SECRET','Secret','alice','private','alice')`)
	seedIssues(t, database, "HIDDEN-2", "OTHER-1", "SECRET-1")
	apitest.WriteHead(t, database, "acme/widgets", 2, left.Head, "open", "HIDDEN-1")
	apitest.WriteHead(t, database, "acme/widgets", own, "lower-head", "open", "HIDDEN-2")
	apitest.WriteHead(t, database, "acme/widgets", hidden, "hidden-head", "open", "SECRET-1")
	apitest.WriteHead(t, database, "acme/widgets", otherPublic, "other-public-head", "open", "OTHER-1")
	bot := mergebotstore.New(database.Pool)
	for i, tc := range []struct {
		name, reason, text string
		beside             int
		limited, says      bool
	}{
		{"a failed test", mergebot.LeftOwnFailure, failed, own, false, true},
		{"failures alone", mergebot.LeftFailedAlone, failed, own, false, true},
		{"cancelled work", mergebot.LeftCancelledThrice, "shard (x86-64-3)", own, false, true},
		{"a file in conflict", mergebot.LeftConflict, "pkg/x.go", own, false, true},
		{"a failed test beside a hidden pull request", mergebot.LeftOwnFailure, failed, hidden, false, false},
		{"failures alone beside a hidden pull request", mergebot.LeftFailedAlone, failed, hidden, false, false},
		{"cancelled work beside a hidden pull request", mergebot.LeftCancelledThrice, "shard (x86-64-3)", hidden, false, false},
		{"a file in conflict beside a hidden pull request", mergebot.LeftConflict, "pkg/x.go", hidden, false, false},
		{"a failed test beside work of a second public project, while nobody is limited", mergebot.LeftOwnFailure, failed, otherPublic, false, true},
		{"a failed test beside a pull request that Dispatch never saw", mergebot.LeftOwnFailure, failed, unseen, false, false},
		{"a file whose path names a hidden issue", mergebot.LeftConflict, ".changes/SECRET-12-fix-Fixed.yaml", own, false, false},
		{"a file whose path names a hidden issue in small letters", mergebot.LeftConflict, ".changes/secret-1-one-pass-Fixed.yaml", own, false, false},
		{"a file whose name joins a hidden issue to the next word", mergebot.LeftConflict, "pkg/SECRET-12_fix.go", own, false, false},
		{"a file whose name holds a hidden issue around a character that nobody sees", mergebot.LeftConflict, "pkg/SEC\u200bRET-12.go", own, false, false},
		{"two files of which each names a hidden issue, with a character between them that nobody sees", mergebot.LeftConflict, "pkg/SECRET-12\u200bSECRET-13", own, false, false},
		{"a job whose name holds a number around a character that nobody sees", mergebot.LeftCancelledThrice, "shard of #7\u200b7", own, false, false},
		{"a file whose name joins an issue of the project to the next word", mergebot.LeftConflict, "pkg/HIDDEN-12_fix.go", own, false, true},
		{"a file whose path names an issue of the project", mergebot.LeftConflict, ".changes/HIDDEN-12-fix-Fixed.yaml", own, false, true},
		{"a job that names a pull request outside the staging", mergebot.LeftCancelledThrice, "shard of #77", own, false, false},
		{"a job that names a member of the staging", mergebot.LeftCancelledThrice, "shard of #41", own, false, true},
		{"a job with the address of a pull request outside the staging", mergebot.LeftCancelledThrice, "shard of https://github.com/acme/widgets/pull/77", own, false, false},
		{"a job with a member's number in another repository", mergebot.LeftCancelledThrice, "shard of acme/other#41", own, false, false},
		{"a test whose label names a pull request outside the staging", mergebot.LeftOwnFailure, "//pkg:pr_77_test", own, false, false},
		{"a test whose label ends in a word with a number", mergebot.LeftOwnFailure, "//pkg:expr3_test", own, false, true},
		{"a failed test beside work of a second public project, once a member is limited", mergebot.LeftOwnFailure, failed, otherPublic, true, false},
		{"a failed test once a member is limited", mergebot.LeftOwnFailure, failed, own, true, true},
	} {
		if tc.limited {
			apitest.SeedExec(t, database, "a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted') on conflict do nothing`)
		}
		head := fmt.Sprintf("%040x", i+1)
		apitest.SeedExec(t, database, "what the staging held", `update merge_bot_stagings
			set members = jsonb_build_array(members->0 || jsonb_build_object('head', $1::text), jsonb_build_object('number', $2::int, 'head', 'other-head'))`, head, tc.beside)
		apitest.SeedExec(t, database, "how the pull request left it", `update merge_bot_staging_left
			set head = $1, reason = $2, test = $3, run = 405, named_pull_requests = null, told_at = null`, head, tc.reason, tc.text)
		untold, err := bot.UntoldLeft(t.Context(), "acme/widgets", 10)
		if err != nil || len(untold) != 1 {
			t.Fatalf("%s: the departures to tell are %+v, %v; want one", tc.name, untold, err)
		}
		if told, err := teller.Tell(t.Context(), untold[0]); !told || err != nil {
			t.Fatalf("%s: Tell = %t %v", tc.name, told, err)
		}
		want, err := delivery.MergeBotTellBodyForTest(untold[0], mergebot.ModeLand, !tc.says)
		if err != nil || strings.Contains(want, tc.text) != tc.says || !strings.Contains(want, "\nReason: ") || !strings.Contains(want, "\nRun: ") {
			t.Fatalf("%s: the wanted comment is %q, %v", tc.name, want, err)
		}
		if body := commentOfTell(t, database, head); body != want {
			t.Errorf("%s: the comment reads\n%q\nwant\n%q", tc.name, body, want)
		}
	}
}
