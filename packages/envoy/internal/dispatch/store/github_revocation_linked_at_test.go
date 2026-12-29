package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

// A revocation the intake parked ends each connection of its user linked at or before the park,
// also one whose token a refresh stored after the park: a refresh links nothing, and a refresh of
// a grant GitHub revoked can store a token GitHub issued before it revoked the grant. It keeps,
// with its reader proof, each connection linked after the park: one linked again over a link made
// before the park (CompleteLink's update) and one linked for the first time (CompleteLink's
// insert). A connection whose link time is not recorded, as for one written before that time was
// recorded, counts as linked before the park.
//
// Fails at 12dce21d, where the cut-off is compared to github_connections.updated_at, which a
// refresh moves: the connection refreshed after the park stays connected with its tokens and its
// proof.
func TestARevocationParkedBeforeARefreshEndsTheRefreshedGrantAndKeepsALinkCompletedAfterThePark(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections, reader := githubAuthorityConnection(t, database)
	const person = "alice@example.com"
	links := 0
	link := func(subject string) {
		t.Helper()
		links++
		principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: subject}
		nonce := fmt.Sprintf("link-%d-of-%s", links, subject)
		if err := connections.StartLink(t.Context(), nonce, person, principal, time.Hour); err != nil {
			t.Fatalf("start link %d, of %s: %v", links, subject, err)
		}
		claim, err := connections.ClaimLink(t.Context(), nonce, person, principal, time.Hour)
		if err != nil {
			t.Fatalf("claim link %d, of %s: %v", links, subject, err)
		}
		tokens := githuboauth.Tokens{
			AccessToken: fmt.Sprintf("link_%d_access_not_a_secret", links), RefreshToken: fmt.Sprintf("link_%d_refresh_not_a_secret", links),
			AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 184 * 24 * time.Hour,
		}
		if err := connections.CompleteLink(t.Context(), claim, githuboauth.User{ID: reader.Key.GitHubUserID, Login: "alice"}, tokens, nil); err != nil {
			t.Fatalf("complete link %d, of %s: %v", links, subject, err)
		}
	}
	link("refreshed")
	link("relinked")
	var park time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&park); err != nil {
		t.Fatal(err)
	}

	before, err := connections.Get(t.Context(), auth.Principal{Issuer: reader.Key.Issuer, Subject: "refreshed"})
	if err != nil || before.State != "connected" {
		t.Fatalf("control: the connection linked before the park reads %+v (%v), want connected", before, err)
	}
	refreshed, err := connections.Refresh(t.Context(), before, &heldProvider{answer: rotatedPair})
	if err != nil || refreshed.State != "connected" || refreshed.TokenGeneration != before.TokenGeneration+1 ||
		refreshed.ConnectionGeneration != before.ConnectionGeneration {
		t.Fatalf("control: the refresh after the park left %+v (%v), want connected at token generation %d and connection generation %d",
			refreshed, err, before.TokenGeneration+1, before.ConnectionGeneration)
	}
	link("relinked")
	link("first-after")
	var refreshWrittenAfter bool
	if err := database.Pool.QueryRow(t.Context(), `select updated_at > $1 from github_connections where issuer = $2 and subject = 'refreshed'`,
		park, reader.Key.Issuer).Scan(&refreshWrittenAfter); err != nil || !refreshWrittenAfter {
		t.Fatalf("control: the refreshed connection reads written after the park %t (%v), want true", refreshWrittenAfter, err)
	}
	githubAuthorityExec(t, database, `insert into github_reader_proofs
		(issuer,subject,github_user_id,connection_generation,token_generation,repository,repository_generation,granted,validated_at)
		select issuer,subject,github_user_id,connection_generation,token_generation,'acme/widgets',0,true,clock_timestamp()
		from github_connections where state = 'connected'`)

	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{GitHubUserID: reader.Key.GitHubUserID, ConnectionsWrittenBy: park})
	for _, row := range []struct {
		subject, why string
		ended        bool
	}{
		{subject: "alice", why: "no link time is recorded for it", ended: true},
		{subject: "refreshed", why: "it was linked before the park, and only its refresh came after", ended: true},
		{subject: "relinked", why: "it was linked again after the park", ended: false},
		{subject: "first-after", why: "it was linked for the first time after the park", ended: false},
	} {
		var state string
		var tokens bool
		var proofs int
		if err := database.Pool.QueryRow(t.Context(), `select state, access_token is not null or refresh_token is not null,
			(select count(*) from github_reader_proofs p where p.issuer = c.issuer and p.subject = c.subject)
			from github_connections c where issuer = $1 and subject = $2`, reader.Key.Issuer, row.subject).Scan(&state, &tokens, &proofs); err != nil {
			t.Fatal(err)
		}
		if row.ended && (state != "reconnect_required" || tokens || proofs != 0) {
			t.Fatalf("after the parked revocation the connection %s is %s, holds a token %t and %d reader proofs; want reconnect_required with no token and no proof, as %s",
				row.subject, state, tokens, proofs, row.why)
		}
		if !row.ended && (state != "connected" || !tokens || proofs != 1) {
			t.Fatalf("after the parked revocation the connection %s is %s, holds a token %t and %d reader proofs; want connected with its tokens and its proof, as %s",
				row.subject, state, tokens, proofs, row.why)
		}
	}
	if ended.Connections != 2 {
		t.Fatalf("the parked revocation counts %d connections ended, want 2", ended.Connections)
	}
}
