package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
// opening with the attributes first and holding words, and c-second opening with second. Each
// opening line writes its attributes in the order the block schema declares them, as pmdoc.Render
// writes them, so a stored version of it reads back byte for byte.
func checksDocument(first, words, second string) string {
	return "Checks\n\n" +
		":::check{#c-first " + first + "}\n" + words + "\n:::\n\n" +
		":::check{#c-second " + second + "}\nThe second check passes.\n:::\n"
}

// checkMarksReason is the reason the marks' case records when it alone carried the approval of
// version from: the opening every carry case writes (carriedReasonPrefix), then that case's change
// and carriedReasonEnd, spelled out byte for byte.
func checkMarksReason(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the marks its check blocks gained, subject or program, where the approved blocks held neither, were the whole change since it.", from)
}

// seededChecksDocument creates markdown as a document, whose version 1 it is, starts a service
// that settles only when the test asks (stagedAhead) and carries by the carry's rules alone
// (formKept), and seeds the document's live text with the same markdown. The document holds no ask
// block, so no settlement has a row to index before the carry reads the version.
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

// An edit that only adds the marks does not reword a check (the spec's Decision of that name).
// Alice approves version 1 of a document of two check blocks; the live tree takes one edit, and
// the agent names version 2 from it, which runs the carry. Her approval carries to version 2 where
// a check block she approved with neither `subject` nor `program` gains one or both and nothing
// else changes, beside a check she approved with a mark that keeps it, and the carried review names
// the marks' case alone (checkMarksCase). It does not carry where the check's words or another of
// its attributes change beside the marks, where the block she approved already held a mark that the
// version changes, or where another block's words change beside a check that gains them. Each
// version is held to the row's text byte for byte, so each row decides on the edit it names.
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
			joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
				_, err := service.NamedVersion(ctx, artifactID, "Named by the agent", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
				return err
			})
			if named := latestVersionNumber(t, service, artifactID); named != 2 {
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
			if reason := approvedReasonAt(t, service, artifactID, 2); reason != checkMarksReason(1) {
				t.Fatalf("the review carried to version 2 reads %q, want %q", reason, checkMarksReason(1))
			}
		})
	}
}
