package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGitHubAuthorityConnectionBelongsToPrincipalAndGeneration(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	connections, reader := linkedReader(t, database)
	principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	c, err := connections.Account(t.Context(), principal)
	if err != nil {
		t.Fatal(err)
	}
	token, err := connections.AccessToken(t.Context(), c)
	if err != nil || token != "throwaway_access" {
		t.Fatalf("current token not opened: %v", err)
	}
	for _, other := range []auth.Principal{{Issuer: principal.Issuer, Subject: "another"}, {Issuer: "https://other.example", Subject: principal.Subject}} {
		got, err := connections.Account(t.Context(), other)
		if err != nil || got.State != "unlinked" || got.ConnectionGeneration != 0 {
			t.Fatalf("other principal inherited connection: %+v %v", got, err)
		}
	}
	exec(t, database, `update github_connections set connection_generation = 3, state = 'unlinked', access_token = null, refresh_token = null`)
	if _, err := connections.AccessToken(t.Context(), c); err == nil {
		t.Fatal("ended connection opened its earlier token")
	}
	ended, err := connections.Account(t.Context(), principal)
	if err != nil || ended.State != "unlinked" || ended.ConnectionGeneration != 3 {
		t.Fatalf("ended generation lost: %+v %v", ended, err)
	}
}

func TestGitHubConnectionsDisconnectEndsOnlyTheCallersConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	connections, reader := linkedReader(t, database)
	principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	exec(t, database, `insert into github_connections
		(issuer,subject,state,github_user_id,github_login,access_token,refresh_token,connection_generation,token_generation,access_expires_at,refresh_expires_at)
		select issuer,'bob',state,github_user_id,github_login,access_token,refresh_token,7,8,now()+interval '1 hour',now()+interval '1 day'
		from github_connections where subject = 'alice'`)
	exec(t, database, `update github_connections set access_expires_at = now()+interval '1 hour',
		refresh_expires_at = now()+interval '1 day' where subject = 'alice'`)
	exec(t, database, `insert into github_reader_proofs
		select issuer,subject,github_user_id,connection_generation,token_generation,'acme/widgets',0,true,now()
		from github_connections`)
	snapshot := func(subject string) string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(t.Context(), `select json_build_array(
			(select row_to_json(c) from github_connections c where subject = $1),
			(select json_agg(p) from github_reader_proofs p where subject = $1))::text`, subject).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	bob := snapshot("bob")
	ended, err := connections.Unlink(t.Context(), database.Pool, principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ended.State != "unlinked" || ended.ConnectionGeneration != reader.Key.ConnectionGeneration+1 ||
		ended.GitHubUserID != 0 || ended.Login != "" || !ended.AccessExpiresAt.IsZero() || !ended.RefreshExpiresAt.IsZero() {
		t.Fatalf("disconnect answered %+v", ended)
	}
	var clean bool
	if err := database.Pool.QueryRow(t.Context(), `select access_token is null and refresh_token is null
		and not exists (select 1 from github_reader_proofs where issuer = $1 and subject = $2)
		from github_connections where issuer = $1 and subject = $2`, principal.Issuer, principal.Subject).Scan(&clean); err != nil || !clean {
		t.Fatalf("disconnect retained tokens or proof: %v %v", clean, err)
	}
	alice := snapshot("alice")
	again, err := connections.Unlink(t.Context(), database.Pool, principal, nil, nil)
	if err != nil || again.ConnectionGeneration != ended.ConnectionGeneration || snapshot("alice") != alice {
		t.Fatalf("second disconnect changed the ended connection: %+v %v", again, err)
	}
	if snapshot("bob") != bob {
		t.Fatal("disconnect changed another principal's row or proof")
	}
}

// TestAnUnlinkAnswersTheConnectionThatItEnded links the account again while GitHub is asked to revoke the old token. The unlink
// answers what it stored, since it reads no row after GitHub's answer.
func TestAnUnlinkAnswersTheConnectionThatItEnded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	connections, reader := linkedReader(t, database)
	provider := &relinkingProvider{relink: func() {
		exec(t, database, `update github_connections set state = 'connected', github_user_id = 11, github_login = 'again', access_token = 'gh1:never-opened',
			connection_generation = connection_generation + 1`)
	}}
	ended, err := connections.Unlink(t.Context(), database.Pool, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}, provider, nil)
	if err != nil || ended.State != Unlinked || ended.ConnectionGeneration != reader.Key.ConnectionGeneration+1 {
		t.Errorf("the unlink answered %+v, %v; want the connection that it ended, at generation %d", ended, err, reader.Key.ConnectionGeneration+1)
	}
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"throwaway_access"}) {
		t.Errorf("the unlink revoked %q, want the access token of the ended connection", revoked)
	}
}

type relinkingProvider struct {
	heldProvider
	relink func()
}

func (p *relinkingProvider) Revoke(ctx context.Context, accessToken string) error {
	p.relink()
	return p.heldProvider.Revoke(ctx, accessToken)
}

//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the line of a failed revocation.
func TestARevocationThatFailsLogsItsFieldsAndNotGitHubsAnswer(t *testing.T) {
	const told = "told-by-github-not-a-secret"
	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			connection, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection: %v", err)
				return
			}
			defer func() { _ = connection.Close() }()
			if _, err := connection.Write([]byte(answer)); err != nil {
				t.Errorf("write the answer: %v", err)
			}
		}
	}
	database := storetest.Open(t)
	for _, answer := range []struct {
		name, fields string
		serve        http.HandlerFunc
	}{
		{"a refusal", "upstream_status=418", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, told, http.StatusTeapot) }},
		{"an unreadable Location", "error_types=", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://["+told)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}},
		{"a broken status line", "error_types=", raw(told + "\r\n\r\n")},
		{"a header line with no colon", "error_types=", raw("HTTP/1.1 204 No Content\r\nSet-Token " + told + "\r\n\r\n")},
	} {
		exec(t, database, `delete from github_connections`)
		connections, reader := linkedReader(t, database)
		github := httptest.NewServer(answer.serve)
		t.Cleanup(github.Close)
		logs := captureLogs(t)
		principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
		if ended, err := connections.Unlink(t.Context(), database.Pool, principal, githuboauth.New("client", "client-secret", "", github.URL), nil); err != nil || ended.State != "unlinked" {
			t.Errorf("%s: unlink = %+v, %v; want the connection ended", answer.name, ended, err)
		}
		out := logs.String()
		if strings.Count(out, "GitHub did not revoke an unlinked GitHub account's token") != 1 || !strings.Contains(out, "github_user_id=10") || !strings.Contains(out, answer.fields) {
			t.Errorf("%s: logged, want one line with github_user_id=10 and %s:\n%s", answer.name, answer.fields, out)
		}
		if strings.Contains(out, told) || strings.Contains(out, "throwaway_access") {
			t.Errorf("%s: the log holds GitHub's words or the token:\n%s", answer.name, out)
		}
	}
}

func TestGitHubAuthorityDurableProofKeysAndStaleWriters(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, reader := linkedReader(t, database)
	const repo = "acme/widgets"
	claim, won, err := Claim(t.Context(), database.Pool, repo, "proof")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	proofKey := reader.Key
	result := Publication{Generation: 0, RepositoryID: 3130,
		Decision: &Decision{Visibility: Private, DecidedAt: claim.StartedAt},
		Reader:   &proofKey, Proof: &Proof{Granted: true, MadeAt: claim.StartedAt}}
	if ok, err := Publish(t.Context(), database.Pool, claim, result); err != nil || !ok {
		t.Fatalf("publish: %v %v", ok, err)
	}
	for _, change := range []func(*Reader){
		func(*Reader) {},
		func(r *Reader) { r.Key.Issuer = "other" },
		func(r *Reader) { r.Key.Subject = "bob" },
		func(r *Reader) { r.Key.GitHubUserID++ },
		func(r *Reader) { r.Key.ConnectionGeneration++ },
		func(r *Reader) { r.Key.TokenGeneration++ },
	} {
		other := reader
		change(&other)
		a, err := Authority(t.Context(), database.Pool, repo, other)
		if err != nil {
			t.Fatal(err)
		}
		if (a.Proof != nil) != (other.Key == reader.Key) {
			t.Fatalf("proof shared with wrong key: %+v", other.Key)
		}
	}
	late, won, err := Claim(t.Context(), database.Pool, repo, "late-proof")
	if err != nil || !won {
		t.Fatalf("late claim: %v %v", won, err)
	}
	result.Decision.DecidedAt = late.StartedAt
	result.Proof.MadeAt = late.StartedAt
	exec(t, database, `update github_repository_generations set generation = 1 where repository = $1`, repo)
	exec(t, database, `update github_connections set token_generation = token_generation + 1`)
	if ok, err := Publish(t.Context(), database.Pool, late, result); err != nil || !ok {
		t.Fatalf("late publication: %v %v", ok, err)
	}
	reader.Key.TokenGeneration++
	a, err := Authority(t.Context(), database.Pool, repo, reader)
	if err != nil {
		t.Fatal(err)
	}
	if a.Generation != 1 || a.Proof != nil {
		t.Fatalf("stale grant restored: %+v", a)
	}
	if verdict, _ := Judge(a.State); verdict == Serve {
		t.Fatal("stale visibility granted source")
	}
	claim, won, err = Claim(t.Context(), database.Pool, repo, "old-connection")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	result.Generation = 1
	result.Decision.Generation = 1
	result.Decision.DecidedAt = claim.StartedAt
	if ok, err := Publish(t.Context(), database.Pool, claim, result); err != nil || !ok {
		t.Fatalf("publication: %v %v", ok, err)
	}
	a, err = Authority(t.Context(), database.Pool, repo, reader)
	if err != nil || a.Proof != nil {
		t.Fatalf("old token writer supplied a new-token proof: %+v %v", a, err)
	}
}

func TestGitHubAuthorityProofPublicationDeletesSupersededAndExpiredProofs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, reader := linkedReader(t, database)
	const repo = "acme/widgets"
	publishProof := func(key string) {
		t.Helper()
		claim, won, err := Claim(t.Context(), database.Pool, repo, key)
		if err != nil || !won {
			t.Fatalf("claim: %v %v", won, err)
		}
		proofKey := reader.Key
		result := Publication{RepositoryID: 3130,
			Decision: &Decision{Visibility: Private, DecidedAt: claim.StartedAt},
			Reader:   &proofKey, Proof: &Proof{Granted: true, MadeAt: claim.StartedAt}}
		if ok, err := Publish(t.Context(), database.Pool, claim, result); err != nil || !ok {
			t.Fatalf("publish the proof at token generation %d: %v %v", proofKey.TokenGeneration, ok, err)
		}
	}
	publishProof("proof at token 3")
	exec(t, database, `update github_connections set token_generation = token_generation + 1 where subject = $1`, reader.Key.Subject)
	reader.Key.TokenGeneration++
	exec(t, database, `insert into github_reader_proofs
		(issuer,subject,github_user_id,connection_generation,token_generation,repository,repository_generation,granted,validated_at)
		values ($1,'bob',20,1,1,$2,0,true,clock_timestamp()),
		($1,'bob',20,1,1,'acme/other',0,true,clock_timestamp() - make_interval(secs => $3))`,
		reader.Key.Issuer, repo, (ProofLifetime + time.Second).Seconds())
	publishProof("proof at token 4")
	var aliceTokens []int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(token_generation order by token_generation), '{}')
		from github_reader_proofs where subject = 'alice' and repository = $1`, repo).Scan(&aliceTokens); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(aliceTokens, []int64{reader.Key.TokenGeneration}) {
		t.Errorf("alice's proofs of %s are at token generations %v, want the current %d alone", repo, aliceTokens, reader.Key.TokenGeneration)
	}
	var bobCurrent, bobExpired int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where repository = $1),
		count(*) filter (where repository = 'acme/other') from github_reader_proofs where subject = 'bob'`, repo).Scan(&bobCurrent, &bobExpired); err != nil {
		t.Fatal(err)
	}
	if bobExpired != 0 {
		t.Errorf("a proof past its lifetime outlived another publication: %d left", bobExpired)
	}
	if bobCurrent != 1 {
		t.Errorf("another reader's current proof is gone: %d left", bobCurrent)
	}
}

func TestGitHubAuthorityReadClaimHasOneWinnerAndRejectsReplacementLoser(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "acme/widgets"
	var wg sync.WaitGroup
	type answer struct {
		claim ReadClaim
		won   bool
		err   error
	}
	answers := make(chan answer, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, won, err := Claim(t.Context(), database.Pool, repo, "file")
			answers <- answer{c, won, err}
		}()
	}
	wg.Wait()
	close(answers)
	var first ReadClaim
	winners := 0
	for a := range answers {
		if a.err != nil {
			t.Fatal(a.err)
		}
		if a.won {
			winners++
			first = a.claim
		}
	}
	if winners != 1 {
		t.Fatalf("claim winners = %d, want 1", winners)
	}
	exec(t, database, `update duty_holds set expires_at = now() where name = $1`, SnippetClaimPrefix+"file")
	publication := Publication{Files: []File{{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "new"}}}
	if ok, err := Publish(t.Context(), database.Pool, first, publication); err != nil || ok {
		t.Fatalf("a claimant past its lease published: %v %v", ok, err)
	}
	second, won, err := Claim(t.Context(), database.Pool, repo, "file")
	if err != nil || !won {
		t.Fatalf("replacement claim: %v %v", won, err)
	}
	if ok, err := Publish(t.Context(), database.Pool, first, publication); err != nil || ok {
		t.Fatalf("a claimant whose claim another holds published: %v %v", ok, err)
	}
	if ok, err := Publish(t.Context(), database.Pool, second, publication); err != nil || !ok {
		t.Fatalf("winner publish: %v %v", ok, err)
	}
	publication.Files[0].Content = "old"
	if ok, err := Publish(t.Context(), database.Pool, first, publication); err != nil || ok {
		t.Fatalf("dead claimant published: %v %v", ok, err)
	}
	file, held, err := FileForNobody(t.Context(), database.Pool, repo, publication.Files[0].Commit, "main.go")
	if err != nil || !held || file.Content != "new" {
		t.Fatalf("shared bytes overwritten: %+v %v %v", file, held, err)
	}
}

func TestAGitHubReadWakesNoDutyStandby(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	listener, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(t.Context(), `listen `+duty.HoldReleasedChannel); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"released", "published"} {
		claim, won, err := Claim(t.Context(), database.Pool, "acme/widgets", key)
		if err != nil || !won {
			t.Fatalf("claim %s: %t %v", key, won, err)
		}
		if key == "released" {
			err = Release(t.Context(), database.Pool, claim)
		} else {
			_, err = Publish(t.Context(), database.Pool, claim, Publication{})
		}
		if err != nil {
			t.Fatalf("end the claim %s: %v", key, err)
		}
		if _, won, err := Claim(t.Context(), database.Pool, "acme/widgets", key); err != nil || !won {
			t.Fatalf("claim %s again: %t %v, want it free", key, won, err)
		}
	}
	exec(t, database, `select pg_notify($1, 'a-duty')`, duty.HoldReleasedChannel)
	heard, err := listener.Conn().WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if heard.Payload != "a-duty" {
		t.Errorf("a standby of a duty hears %q from a read of GitHub, want its own duty's release first", heard.Payload)
	}
}

func TestGitHubAuthoritySharedCacheBoundsAndRefLifetime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "acme/widgets"
	claim, won, err := Claim(t.Context(), database.Pool, repo, "bounds")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	at := databaseNow(t, database.Pool)
	files := make([]File, 34)
	for i := range files {
		files[i] = File{Commit: strings.Repeat("a", 40), Path: fmt.Sprintf("%d.go", i), Content: strings.Repeat("x", 1<<20)}
	}
	if ok, err := Publish(t.Context(), database.Pool, claim, Publication{Files: files, Blob: "main/0.go", ResolvedAt: at}); err != nil || !ok {
		t.Fatalf("publish: %v %v", ok, err)
	}
	var charge int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(charge),0) from github_snippet_files where not undrawable`).Scan(&charge); err != nil {
		t.Fatal(err)
	}
	if charge > SnippetFilesBytes {
		t.Fatalf("shared file cache charge %d exceeds SnippetFilesBytes, %d", charge, SnippetFilesBytes)
	}
	claim, won, err = Claim(t.Context(), database.Pool, repo, "ref")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	if ok, err := Publish(t.Context(), database.Pool, claim, Publication{Files: []File{{Commit: strings.Repeat("b", 40), Path: "new.go", Content: "new"}}, Blob: "main/new.go", ResolvedAt: at}); err != nil || !ok {
		t.Fatalf("publish ref: %v %v", ok, err)
	}
	if _, _, held, err := BranchForNobody(t.Context(), database.Pool, repo, "main/new.go", at.Add(SnippetBranchFresh-time.Nanosecond)); err != nil || !held {
		t.Fatalf("fresh ref lost: %v %v", held, err)
	}
	if _, _, held, err := BranchForNobody(t.Context(), database.Pool, repo, "main/new.go", at.Add(SnippetBranchFresh)); err != nil || held {
		t.Fatalf("ref valid at equality: %v %v", held, err)
	}
}

func TestARequestThatDisconnectsGitHubDeletesItsPersonsProofs(t *testing.T) {
	t.Parallel()
	database, requests, ctx, reader := snippetsClosedToRequests(t)
	exec(t, database, `alter table github_connections disable row level security`)
	claim, won, err := Claim(ctx, requests, "acme/widgets", "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	if published, err := Publish(ctx, requests, claim, Publication{
		Reader: &reader.Key, Proof: &Proof{Granted: true, MadeAt: claim.StartedAt},
	}); err != nil || !published {
		t.Fatalf("publish the proof: %t %v", published, err)
	}
	connections := NewConnections(requests, testSigningKey)
	person := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	want := func(when string, state string, proofs int) {
		t.Helper()
		var stored string
		if err := database.Pool.QueryRow(t.Context(), `select state from github_connections`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if rows := countSnippetRows(t, t.Context(), database.Pool); stored != state || rows.proofs != proofs {
			t.Errorf("%s the account is %s with %d proofs, want %s with %d", when, stored, rows.proofs, state, proofs)
		}
	}
	disconnect := func(rules ...ownerrule.Rule) error {
		_, err := connections.Unlink(store.WithOwnerRules(ctx, "DELETE /me/github-account", rules), requests, person, nil, nil)
		return err
	}
	for _, alone := range []ownerrule.Rule{OwnerEndsOwnConnection, OwnerEndsReaderProofs} {
		if err := disconnect(alone); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("a route that declares only the rule %q disconnects the account: %v", alone, err)
		}
	}
	want("after the refused disconnects", "connected", 1)
	if err := disconnect(OwnerEndsOwnConnection, OwnerEndsReaderProofs); err != nil {
		t.Error(err)
	}
	want("after the disconnect", "unlinked", 0)
}
