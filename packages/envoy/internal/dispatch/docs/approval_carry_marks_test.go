package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	firstCheck  = `surface="cli" run="go test ./first" when="before_merge"`
	secondCheck = `surface="api" run="go test ./second" when="before_merge"`
	firstWords  = "The first check passes."
	gainedMarks = ` subject="production" program="dispatch"`
)

// carryVerdict judges a carry over every case, as decideCarry does for a person's approval.
// decideCarry names its cases itself, because a parent's approval carries over fewer of them.
func carryVerdict(input carryInput) (string, bool, error) {
	return carryVerdictOver(context.Background(), doctext.Go(), input, carryCases[:])
}

func checksDocument(first, words, second string) string {
	return "Checks\n\n" +
		":::check{#c-first " + first + "}\n" + words + "\n:::\n\n" +
		":::check{#c-second " + second + "}\nThe second check passes.\n:::\n"
}

func seededChecksDocument(t *testing.T, markdown string) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, markdown)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead})
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, markdown)
	return database, service, artifactID
}

func TestAnApprovalCarriesOverAnEditThatOnlyAddsTheMarks(t *testing.T) {
	t.Parallel()
	const reworded = "The first check passes twice."
	approved := checksDocument(firstCheck, firstWords, secondCheck)
	for _, row := range []struct {
		name     string
		approved string
		version  string
		carries  bool
	}{
		{"a check approved with neither mark gains both", approved, checksDocument(firstCheck+gainedMarks, firstWords, secondCheck), true},
		{"a check approved with neither mark gains subject alone", approved, checksDocument(firstCheck+` subject="production"`, firstWords, secondCheck), true},
		{"a check approved with neither mark gains program alone", approved, checksDocument(firstCheck+` program="dispatch"`, firstWords, secondCheck), true},
		{"a check approved with neither mark gains subject production and an empty program", approved, checksDocument(firstCheck+` subject="production" program=""`, firstWords, secondCheck), true},
		{"a check approved with neither mark gains an empty program alone", approved, checksDocument(firstCheck+` program=""`, firstWords, secondCheck), true},
		{"a check approved with subject alone gains program", checksDocument(firstCheck+` subject="production"`, firstWords, secondCheck), checksDocument(firstCheck+gainedMarks, firstWords, secondCheck), true},
		{"a check approved with program alone gains subject", checksDocument(firstCheck+` program="dispatch"`, firstWords, secondCheck), checksDocument(firstCheck+gainedMarks, firstWords, secondCheck), true},
		{"a check approved with subject alone loses it and gains program", checksDocument(firstCheck+` subject="production"`, firstWords, secondCheck), checksDocument(firstCheck+` program="dispatch"`, firstWords, secondCheck), false},
		{"the check gains both and its words change", approved, checksDocument(firstCheck+gainedMarks, reworded, secondCheck), false},
		{"the check gains both and its surface changes", approved, checksDocument(`surface="browser" run="go test ./first" when="before_merge"`+gainedMarks, firstWords, secondCheck), false},
		{"a check approved with subject code changes it", checksDocument(firstCheck+` subject="code"`, firstWords, secondCheck), checksDocument(firstCheck+gainedMarks, firstWords, secondCheck), false},
		{"a check approved with subject code keeps it while the other gains both", checksDocument(firstCheck+` subject="code"`, firstWords, secondCheck), checksDocument(firstCheck+` subject="code"`, firstWords, secondCheck+gainedMarks), true},
		{"the second check gains both while the first one's words change", approved, checksDocument(firstCheck, reworded, secondCheck+gainedMarks), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service, artifactID := seededChecksDocument(t, row.approved)
			if stored := storedVersionMarkdown(t, database, artifactID, 1); stored != row.approved {
				t.Fatalf("version 1 = %q, want the approved text %q byte for byte", stored, row.approved)
			}
			approveStoredVersion(t, database, artifactID, 1, "alice")

			edited, err := pmdoc.Parse(row.version)
			if err != nil {
				t.Fatalf("parse the version's text: %v", err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return edited })
			if named := namedVersionByTheAgent(t, service, artifactID, "Named by the agent"); named != 2 {
				t.Fatalf("the latest version is %d after the named version, want 2", named)
			}
			if stored := storedVersionMarkdown(t, database, artifactID, 2); stored != row.version {
				t.Fatalf("version 2 = %q, want the row's text %q byte for byte", stored, row.version)
			}

			reviews, approvals := carriedReviews(t, database, artifactID)
			if !row.carries {
				if reviews != 1 || approvals != 0 {
					t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
				}
				return
			}
			if reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version 2", reviews, approvals)
			}
			requireCarriesVersion(t, database, artifactID, 2, 1)
		})
	}
}

func TestAnApprovalCarriesOverTheOtherWritersSpelling(t *testing.T) {
	t.Parallel()
	const bare, editors = "See [one] first.\n\n", "See \\[one] first.\n\n"
	const inline, defined = "See [one](https://example.com/one) first.\n\n", "See [one][first] first.\n\n[first]: https://example.com/one\n\n"
	approved := checksDocument(firstCheck, firstWords, secondCheck)
	gained := checksDocument(firstCheck+gainedMarks, firstWords, secondCheck)
	for _, row := range []struct {
		name         string
		live, stored string
		writer       int
		version      string
		carries      bool
	}{
		{"an older build wrote it", bare, editors, pmdoc.RendererVersion - 1, gained, true},
		{"the editor wrote it", bare, editors, doctext.EditorWriter, gained, true},
		{"it has this build's number", bare, editors, pmdoc.RendererVersion, gained, true},
		{"the editor wrote it, and the words change", bare, editors, doctext.EditorWriter, checksDocument(firstCheck+gainedMarks, "The first check passes twice.", secondCheck), false},
		{"it defines a link, which its blocks do not hold", inline, defined, doctext.EditorWriter, gained, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service, artifactID := seededChecksDocument(t, row.live+approved)
			respellLatestVersion(t, database, artifactID, row.stored+approved, row.writer)
			approveStoredVersion(t, database, artifactID, 1, "alice")
			edited, err := pmdoc.ParseRendering(row.live + row.version)
			if err != nil {
				t.Fatalf("parse the version's text: %v", err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return edited })
			if named := namedVersionByTheAgent(t, service, artifactID, "Named by the agent"); named != 2 {
				t.Fatalf("the latest version is %d after the named version, want 2", named)
			}
			reviews, approvals := carriedReviews(t, database, artifactID)
			if carried := reviews == 2 && approvals == 1; carried != row.carries {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried: %t", reviews, approvals, row.carries)
			}
			if row.carries {
				requireCarriesVersion(t, database, artifactID, 2, 1)
			}
		})
	}
}

const (
	renamedRun   = `surface="cli" run="go test ./first -run TestRenamed" when="before_merge"`
	queueNote    = "Queue the pull request once both checks pass.\n"
	queueSection = "## Queue\n\nQueue the pull request once both checks pass.\n\nKeep it queued across drafts.\n"
)

func runsDocument(before, first, words, second, after string) string {
	return "Checks\n\n" + before +
		":::check{#c-first " + first + "}\n" + words + "\n:::\n\n" +
		":::check{#c-second " + second + "}\nThe second check passes.\n:::\n" + after
}

func TestAnApprovalCarriesOverAnEditOfHowItsWorkRuns(t *testing.T) {
	t.Parallel()
	const reworded = "The first check passes twice."
	queueFirst := runsDocument(queueNote+"\n", firstCheck, firstWords, secondCheck, "")
	sectionFirst := runsDocument(queueSection+"\n", firstCheck, firstWords, secondCheck, "")
	for _, row := range []struct {
		name     string
		approved string
		version  string
		carries  bool
	}{
		{"a check's run names a renamed test", queueFirst, runsDocument(queueNote+"\n", renamedRun, firstWords, secondCheck, ""), true},
		{"both checks' runs change", queueFirst, runsDocument(queueNote+"\n", renamedRun, firstWords, `surface="api" run="go test ./second -run TestMoved" when="before_merge"`, ""), true},
		{"the queue instructions move below the checks", queueFirst, runsDocument("", firstCheck, firstWords, secondCheck, "\n"+queueNote), true},
		{"a queue section, its heading and two paragraphs, moves below the checks", sectionFirst, runsDocument("", firstCheck, firstWords, secondCheck, "\n"+queueSection), true},
		{"a run changes and the queue instructions move", queueFirst, runsDocument("", renamedRun, firstWords, secondCheck, "\n"+queueNote), true},
		{"the run and the check's words change", queueFirst, runsDocument(queueNote+"\n", renamedRun, reworded, secondCheck, ""), false},
		{"the run changes and the check gains a negative control", queueFirst, runsDocument(queueNote+"\n", renamedRun+` negative_control="Break it and watch this fail."`, firstWords, secondCheck, ""), false},
		{"the run and when change", queueFirst, runsDocument(queueNote+"\n", `surface="cli" run="go test ./first -run TestRenamed" when="after_merge"`, firstWords, secondCheck, ""), false},
		{"the run and surface change", queueFirst, runsDocument(queueNote+"\n", `surface="browser" run="go test ./first -run TestRenamed" when="before_merge"`, firstWords, secondCheck, ""), false},
		{"the run changes and the check gains a mark", queueFirst, runsDocument(queueNote+"\n", renamedRun+gainedMarks, firstWords, secondCheck, ""), true},
		{"a run changes and a third check is added", queueFirst, runsDocument(queueNote+"\n", renamedRun, firstWords, secondCheck, "\n:::check{#c-third "+secondCheck+"}\nThe third check passes.\n:::\n"), false},
		{"a run changes and the second check is removed", queueFirst, "Checks\n\n" + queueNote + "\n:::check{#c-first " + renamedRun + "}\n" + firstWords + "\n:::\n", false},
		{"the queue instructions are reworded", queueFirst, runsDocument("Queue the pull request once every check passes.\n\n", firstCheck, firstWords, secondCheck, ""), false},
		{"a queue paragraph is added", queueFirst, runsDocument(queueNote+"\nKeep it queued across drafts.\n\n", firstCheck, firstWords, secondCheck, ""), false},
		{"the queue instructions are removed", queueFirst, runsDocument("", firstCheck, firstWords, secondCheck, ""), false},
		{"the queue instructions move and are held twice", queueFirst, runsDocument(queueNote+"\n", firstCheck, firstWords, secondCheck, "\n"+queueNote), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service, artifactID := seededChecksDocument(t, row.approved)
			if stored := storedVersionMarkdown(t, database, artifactID, 1); stored != row.approved {
				t.Fatalf("version 1 = %q, want the approved text %q byte for byte", stored, row.approved)
			}
			approveStoredVersion(t, database, artifactID, 1, "alice")

			edited, err := pmdoc.Parse(row.version)
			if err != nil {
				t.Fatalf("parse the version's text: %v", err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return edited })
			if named := namedVersionByTheAgent(t, service, artifactID, "Named by the agent"); named != 2 {
				t.Fatalf("the latest version is %d after the named version, want 2", named)
			}
			if stored := storedVersionMarkdown(t, database, artifactID, 2); stored != row.version {
				t.Fatalf("version 2 = %q, want the row's text %q byte for byte", stored, row.version)
			}

			reviews, approvals := carriedReviews(t, database, artifactID)
			if !row.carries {
				if reviews != 1 || approvals != 0 {
					t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
				}
				return
			}
			if reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version 2", reviews, approvals)
			}
			requireCarriesVersion(t, database, artifactID, 2, 1)
		})
	}
}

const checkAndAskDocument = "Checks\n\n" +
	":::check{#c-first " + firstCheck + "}\n" + firstWords + "\n:::\n\n" +
	":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

func seededCheckAndAskDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database, service, artifactID := seededChecksDocument(t, checkAndAskDocument)
	armSettlement(service, artifactID)
	testwait.Until(t, "settlement to index the block", func() (int, bool) {
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows, rows == 1
	})
	return database, service, artifactID
}

func requireCarriesVersion(t *testing.T, database *store.Store, artifactID string, version, want int) {
	t.Helper()
	var carries *int
	if err := database.Pool.QueryRow(context.Background(), `
		select carries_version from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'
	`, artifactID, version).Scan(&carries); err != nil {
		t.Fatalf("read the carry of version %d: %v", version, err)
	}
	if carries == nil {
		t.Fatalf("the review carried to version %d records no carries_version, want version %d, the one alice approved", version, want)
	}
	if *carries != want {
		t.Fatalf("the review carried to version %d records carries_version %d, want version %d, the one alice approved", version, *carries, want)
	}
}

func TestASecondEditThatAddsTheOtherMarkAfterACarryCarriesAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		firstMark, firstValue   string
		secondMark, secondValue string
	}{
		{"subject first then program", "subject", "production", "program", "dispatch"},
		{"program first then subject", "program", "dispatch", "subject", "production"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service, artifactID := seededChecksDocument(t, checksDocument(firstCheck, firstWords, secondCheck))
			approveStoredVersion(t, database, artifactID, 1, "alice")
			gainMark := func(mark, value string) {
				t.Helper()
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					blockByID(tree, "c-first").Attrs.Block[mark] = value
					return tree
				})
			}

			gainMark(row.firstMark, row.firstValue)
			if first := namedVersionByTheAgent(t, service, artifactID, "The first mark"); first != 2 {
				t.Fatalf("the latest version is %d after the first named version, want 2", first)
			}
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version 2", reviews, approvals)
			}
			requireCarriesVersion(t, database, artifactID, 2, 1)

			gainMark(row.secondMark, row.secondValue)
			if second := namedVersionByTheAgent(t, service, artifactID, "The second mark"); second != 3 {
				t.Fatalf("the latest version is %d after the second named version, want 3", second)
			}
			if markdown := storedVersionMarkdown(t, database, artifactID, 3); !strings.Contains(markdown, ":::check{#c-first "+firstCheck+gainedMarks+"}\n") {
				t.Fatalf("version 3 = %q, want the check holding both marks", markdown)
			}
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 3 || approvals != 2 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version 2 and then to version 3", reviews, approvals)
			}
			requireCarriesVersion(t, database, artifactID, 3, 1)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestACarriedApprovalCarriedAgainNamesTheVersionItWasCarriedTo(t *testing.T) {
	t.Parallel()
	gainMarks := func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Type == "check" && node.ID() == "c-first" {
					node.Attrs.Block["subject"], node.Attrs.Block["program"] = "production", "dispatch"
				}
				return true
			})
			return tree
		})
	}
	answer := func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	}
	for _, row := range []struct {
		name          string
		first, second func(t *testing.T, service *Service, artifactID string)
	}{
		{"the marks, then the ask block's server-owned attributes", gainMarks, answer},
		{"the ask block's server-owned attributes, then the marks", answer, gainMarks},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service, artifactID := seededCheckAndAskDocument(t)
			approved := latestVersionNumber(t, service, artifactID)
			approveStoredVersion(t, database, artifactID, approved, "alice")
			opening := fmt.Sprintf(carriedReasonPrefix, approved)
			requireCarriedReason := func(version int, end string) {
				t.Helper()
				if reason := approvedReasonAt(t, service, artifactID, version); !strings.HasPrefix(reason, opening) || !strings.HasSuffix(reason, end) {
					t.Fatalf("the review carried to version %d reads %q, want it to open with %q and end with %q", version, reason, opening, end)
				}
			}

			row.first(t, service, artifactID)
			if first := namedVersionByTheAgent(t, service, artifactID, "The first change"); first != approved+1 {
				t.Fatalf("the latest version is %d after the first named version, want %d", first, approved+1)
			}
			requireCarriesVersion(t, database, artifactID, approved+1, approved)
			requireCarriedReason(approved+1, carriedReasonEnd)

			row.second(t, service, artifactID)
			if second := namedVersionByTheAgent(t, service, artifactID, "The second change"); second != approved+2 {
				t.Fatalf("the latest version is %d after the second named version, want %d", second, approved+2)
			}
			markdown := storedVersionMarkdown(t, database, artifactID, approved+2)
			if !strings.Contains(markdown, ":::check{#c-first "+firstCheck+gainedMarks+"}\n") ||
				!strings.Contains(askOpeningLine(markdown, "region"), ` state="answered" answered_by="alice" answered_at="`) {
				t.Fatalf("version %d = %q, want the check holding both marks and the ask block holding alice's answer's kept state", approved+2, markdown)
			}
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 3 || approvals != 2 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version %d and then to version %d", reviews, approvals, approved+1, approved+2)
			}
			requireCarriesVersion(t, database, artifactID, approved+2, approved)
			requireCarriedReason(approved+2, fmt.Sprintf(carriedChainReasonEnd, approved+1))
		})
	}
}
