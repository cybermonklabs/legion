package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The check blocks of checksDocument: firstCheck and secondCheck are the attributes c-first and
// c-second open with in the approved version, firstWords the words of c-first, and gainedMarks the
// two marks a version adds to one of them, what the check reads and the program it reads.
const (
	firstCheck  = `surface="cli" run="go test ./first" when="before_merge"`
	secondCheck = `surface="api" run="go test ./second" when="before_merge"`
	firstWords  = "The first check passes."
	gainedMarks = ` subject="production" program="dispatch"`
)

// checksDocument is a document of two check blocks, as a Verification document holds them: c-first
// opening with the attributes first and holding words, and c-second opening with second.
func checksDocument(first, words, second string) string {
	return "Checks\n\n" +
		":::check{#c-first " + first + "}\n" + words + "\n:::\n\n" +
		":::check{#c-second " + second + "}\nThe second check passes.\n:::\n"
}

// seededChecksDocument creates markdown as a document, whose version 1 it is, starts a service
// that settles only when the test asks (stagedAhead) and carries by the carry's rules alone
// (formKept), and seeds the document's live text with the same markdown. It runs no settlement,
// so an ask block the document holds has no row for the carry to read yet
// (seededCheckAndAskDocument settles one).
func seededChecksDocument(t *testing.T, markdown string) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, markdown)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead})
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, markdown)
	return database, service, artifactID
}

// An edit that only adds subject or program where the approved check lacked that mark does not
// reword the check. Alice approves version 1 of a document of two check blocks; the live tree takes
// one edit, and the agent names version 2 from it, which runs the carry. Her approval carries where
// each check gains only marks it lacked and keeps each mark it held, with nothing else changed, and
// the carried review records version 1, the one she approved (carries_version). It does not carry
// where a mark she approved changes or goes, where the check's words or another attribute change
// beside the marks, or where another block's words change. Each stored version is held to the row's
// parsed tree and explicit check attributes, so each row decides on the edit it names regardless of
// empty-attribute Markdown spelling. A mark is held where the block holds the attribute, an empty
// program included, as the daemon reads it.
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
		{"a check approved with an empty program loses it", checksDocument(firstCheck+` program=""`, firstWords, secondCheck), approved, false},
		{"a check approved with an empty program changes it", checksDocument(firstCheck+` program=""`, firstWords, secondCheck), checksDocument(firstCheck+` program="dispatch"`, firstWords, secondCheck), false},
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
			requireStoredChecksTree(t, database, artifactID, 1, row.approved)
			approveStoredVersion(t, database, artifactID, 1, "alice")

			edited, err := pmdoc.Parse(row.version)
			if err != nil {
				t.Fatalf("parse the version's text: %v", err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return edited })
			if named := namedVersionByTheAgent(t, service, artifactID, "Named by the agent"); named != 2 {
				t.Fatalf("the latest version is %d after the named version, want 2", named)
			}
			requireStoredChecksTree(t, database, artifactID, 2, row.version)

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

// requireStoredChecksTree fails unless version number of artifactID parses to the same tree as
// wantMarkdown, keeping every check block's explicit mark presence (an empty program held distinct
// from absent).
func requireStoredChecksTree(t *testing.T, database *store.Store, artifactID string, number int, wantMarkdown string) {
	t.Helper()
	stored := storedVersionMarkdown(t, database, artifactID, number)
	got, err := pmdoc.Parse(stored)
	if err != nil {
		t.Fatalf("parse stored version %d (%q): %v", number, stored, err)
	}
	want, err := pmdoc.Parse(wantMarkdown)
	if err != nil {
		t.Fatalf("parse expected version %d (%q): %v", number, wantMarkdown, err)
	}
	if !got.Equal(want) {
		t.Fatalf("version %d = %q, whose tree differs from expected %q", number, stored, wantMarkdown)
	}
	for _, id := range []string{"c-first", "c-second"} {
		gotBlock, wantBlock := blockByID(got, id), blockByID(want, id)
		if gotBlock == nil || wantBlock == nil || gotBlock.Type != "check" || wantBlock.Type != "check" {
			t.Fatalf("version %d check %q: got %v, want %v", number, id, gotBlock, wantBlock)
		}
		gotProgram, gotProgramHeld := pmdoc.CheckOf(gotBlock).Program()
		wantProgram, wantProgramHeld := pmdoc.CheckOf(wantBlock).Program()
		gotSubject, gotSubjectHeld := pmdoc.CheckOf(gotBlock).Subject()
		wantSubject, wantSubjectHeld := pmdoc.CheckOf(wantBlock).Subject()
		if gotProgram != wantProgram || gotProgramHeld != wantProgramHeld || gotSubject != wantSubject || gotSubjectHeld != wantSubjectHeld {
			t.Fatalf("version %d check %q marks = program:(%q,%t) subject:(%q,%t), want program:(%q,%t) subject:(%q,%t) in %q",
				number, id, gotProgram, gotProgramHeld, gotSubject, gotSubjectHeld, wantProgram, wantProgramHeld, wantSubject, wantSubjectHeld, stored)
		}
	}
}

// checkAndAskDocument is a document of one check block, c-first, which holds neither mark, and one
// ask block, region, as regionSpec holds it.
const checkAndAskDocument = "Checks\n\n" +
	":::check{#c-first " + firstCheck + "}\n" + firstWords + "\n:::\n\n" +
	":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

// seededCheckAndAskDocument is seededChecksDocument over checkAndAskDocument, returned once
// settlement has indexed the ask block as an ask of the document, the row the carry reads
// (asksAgreeWithTheirNodes). That settlement runs at once (SettleNow), and it is the last one
// before the test's cleanup, as seededRegionDocument's is: no settlement versions an answer on its
// own before the test names a version.
func seededCheckAndAskDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database, service, artifactID := seededChecksDocument(t, checkAndAskDocument)
	service.SettleNow(artifactID)
	testwait.Until(t, "settlement to index the block", func() (int, bool) {
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows, rows == 1
	})
	return database, service, artifactID
}

// requireCarriesVersion checks which original approved version a carried review records.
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

// Adding one mark and then the other carries the approval twice, in either order: each carried
// review records version 1, the one alice approved (carries_version), and version 3 holds both
// marks.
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
			requireStoredChecksTree(t, database, artifactID, 3, checksDocument(firstCheck+gainedMarks, firstWords, secondCheck))
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 3 || approvals != 2 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version 2 and then to version 3", reviews, approvals)
			}
			requireCarriesVersion(t, database, artifactID, 3, 1)
		})
	}
}

// Alice approves a document of an unmarked check block and an ask block. The agent names one
// version after the check gains both marks and one after alice answers the ask, in either order,
// and her approval carries to each: each carried review records the version she approved
// (carries_version), and its reason opens on that version (carriedReasonPrefix). The first reason
// ends on the changes since that approval (carriedReasonEnd), and the second names the version
// the approval was carried to, the one its changes are since (carriedChainReasonEnd). The last
// version holds both marks and the ask block's state, answerer and time, which a version keeps of
// an answer (keptAskState).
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
			tree, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("parse version %d (%q): %v", approved+2, markdown, err)
			}
			check, ask := blockByID(tree, "c-first"), blockByID(tree, "region")
			if check == nil || check.Type != "check" || ask == nil || ask.Type != "ask" {
				t.Fatalf("version %d = %q, want check c-first and ask region", approved+2, markdown)
			}
			subject, subjectHeld := pmdoc.CheckOf(check).Subject()
			program, programHeld := pmdoc.CheckOf(check).Program()
			state, stateHeld := pmdoc.AskOf(ask).State()
			answeredBy, answeredByHeld := pmdoc.AskOf(ask).AnsweredBy()
			answeredAt, answeredAtHeld := pmdoc.AskOf(ask).AnsweredAt()
			if !subjectHeld || subject != "production" || !programHeld || program != "dispatch" ||
				!stateHeld || state != pmdoc.AskStateAnswered || !answeredByHeld || answeredBy != "alice" || !answeredAtHeld || answeredAt == "" {
				t.Fatalf("version %d = %q, want check c-first holding both marks and ask region holding alice's answered state", approved+2, markdown)
			}
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 3 || approvals != 2 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version %d and then to version %d", reviews, approvals, approved+1, approved+2)
			}
			requireCarriesVersion(t, database, artifactID, approved+2, approved)
			requireCarriedReason(approved+2, fmt.Sprintf(carriedChainReasonEnd, approved+1))
		})
	}
}
