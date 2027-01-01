package store

import (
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
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

func githubAuthorityExec(t *testing.T, database *Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func githubAuthorityConnection(t *testing.T, database *Store) (*GitHubConnections, githubauthority.Reader) {
	t.Helper()
	key := githubauthority.ReaderKey{Issuer: "https://issuer.example", Subject: "alice", GitHubUserID: 10, ConnectionGeneration: 2, TokenGeneration: 3}
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	owner := githubConnectionOwner(key)
	access := connections.seal.seal(owner, githubAccessToken, "throwaway_access")
	refresh := connections.seal.seal(owner, githubRefreshToken, "throwaway_refresh")
	githubAuthorityExec(t, database, `insert into github_connections
		(issuer,subject,state,github_user_id,github_login,access_token,refresh_token,connection_generation,token_generation)
		values ($1,$2,'connected',$3,'alice',$4,$5,2,3)`, key.Issuer, key.Subject, key.GitHubUserID, access, refresh)
	return connections, githubauthority.Reader{Linked: true, Key: key}
}

func TestGitHubAuthorityConnectionBelongsToPrincipalAndGeneration(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections, reader := githubAuthorityConnection(t, database)
	principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	c, err := connections.Get(t.Context(), principal)
	if err != nil {
		t.Fatal(err)
	}
	token, err := connections.AccessToken(t.Context(), c)
	if err != nil || token != "throwaway_access" {
		t.Fatalf("current token not opened: %v", err)
	}
	for _, other := range []auth.Principal{{Issuer: principal.Issuer, Subject: "another"}, {Issuer: "https://other.example", Subject: principal.Subject}} {
		got, err := connections.Get(t.Context(), other)
		if err != nil || got.State != "unlinked" || got.ConnectionGeneration != 0 {
			t.Fatalf("other principal inherited connection: %+v %v", got, err)
		}
	}
	githubAuthorityExec(t, database, `update github_connections set connection_generation = 3, state = 'unlinked', access_token = null, refresh_token = null`)
	if _, err := connections.AccessToken(t.Context(), c); err == nil {
		t.Fatal("ended connection opened its earlier token")
	}
	ended, err := connections.Get(t.Context(), principal)
	if err != nil || ended.State != "unlinked" || ended.ConnectionGeneration != 3 {
		t.Fatalf("ended generation lost: %+v %v", ended, err)
	}
}

func TestGitHubConnectionsDisconnectEndsOnlyTheCallersConnection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections, reader := githubAuthorityConnection(t, database)
	principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	githubAuthorityExec(t, database, `insert into github_connections
		(issuer,subject,state,github_user_id,github_login,access_token,refresh_token,connection_generation,token_generation,access_expires_at,refresh_expires_at)
		select issuer,'bob',state,github_user_id,github_login,access_token,refresh_token,7,8,now()+interval '1 hour',now()+interval '1 day'
		from github_connections where subject = 'alice'`)
	githubAuthorityExec(t, database, `update github_connections set access_expires_at = now()+interval '1 hour',
		refresh_expires_at = now()+interval '1 day' where subject = 'alice'`)
	githubAuthorityExec(t, database, `insert into github_reader_proofs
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
	ended, err := connections.Unlink(t.Context(), principal, nil)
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
	again, err := connections.Unlink(t.Context(), principal, nil)
	if err != nil || again.ConnectionGeneration != ended.ConnectionGeneration || snapshot("alice") != alice {
		t.Fatalf("second disconnect changed the ended connection: %+v %v", again, err)
	}
	if snapshot("bob") != bob {
		t.Fatal("disconnect changed another principal's row or proof")
	}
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
	database := openTestStore(t)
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
		githubAuthorityExec(t, database, `delete from github_connections`)
		connections, reader := githubAuthorityConnection(t, database)
		github := httptest.NewServer(answer.serve)
		t.Cleanup(github.Close)
		logs := captureLogs(t)
		principal := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
		if ended, err := connections.Unlink(t.Context(), principal, githuboauth.New("client", "client-secret", "", github.URL)); err != nil || ended.State != "unlinked" {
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
	database := openTestStore(t)
	_, reader := githubAuthorityConnection(t, database)
	cache := GitHubSnippets{Pool: database.Pool}
	const repo = "acme/widgets"
	claim, won, err := cache.Claim(t.Context(), repo, "proof")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	proofKey := reader.Key
	result := GitHubPublication{Generation: 0, RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
		Reader:   &proofKey, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt}}
	if ok, err := cache.Publish(t.Context(), claim, result); err != nil || !ok {
		t.Fatalf("publish: %v %v", ok, err)
	}
	for _, change := range []func(*githubauthority.Reader){
		func(*githubauthority.Reader) {},
		func(r *githubauthority.Reader) { r.Key.Issuer = "other" },
		func(r *githubauthority.Reader) { r.Key.Subject = "bob" },
		func(r *githubauthority.Reader) { r.Key.GitHubUserID++ },
		func(r *githubauthority.Reader) { r.Key.ConnectionGeneration++ },
		func(r *githubauthority.Reader) { r.Key.TokenGeneration++ },
	} {
		other := reader
		change(&other)
		a, err := cache.Authority(t.Context(), repo, other)
		if err != nil {
			t.Fatal(err)
		}
		if (a.Proof != nil) != (other.Key == reader.Key) {
			t.Fatalf("proof shared with wrong key: %+v", other.Key)
		}
	}
	late, won, err := cache.Claim(t.Context(), repo, "late-proof")
	if err != nil || !won {
		t.Fatalf("late claim: %v %v", won, err)
	}
	result.Decision.DecidedAt = late.StartedAt
	result.Proof.MadeAt = late.StartedAt
	githubAuthorityExec(t, database, `update github_repository_generations set generation = 1 where repository = $1`, repo)
	githubAuthorityExec(t, database, `update github_connections set token_generation = token_generation + 1`)
	if ok, err := cache.Publish(t.Context(), late, result); err != nil || !ok {
		t.Fatalf("late publication: %v %v", ok, err)
	}
	reader.Key.TokenGeneration++
	a, err := cache.Authority(t.Context(), repo, reader)
	if err != nil {
		t.Fatal(err)
	}
	if a.Generation != 1 || a.Proof != nil {
		t.Fatalf("stale grant restored: %+v", a)
	}
	if verdict, _ := githubauthority.Judge(a.State); verdict == githubauthority.Serve {
		t.Fatal("stale visibility granted source")
	}
	claim, won, err = cache.Claim(t.Context(), repo, "old-connection")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	result.Generation = 1
	result.Decision.Generation = 1
	result.Decision.DecidedAt = claim.StartedAt
	if ok, err := cache.Publish(t.Context(), claim, result); err != nil || !ok {
		t.Fatalf("publication: %v %v", ok, err)
	}
	a, err = cache.Authority(t.Context(), repo, reader)
	if err != nil || a.Proof != nil {
		t.Fatalf("old token writer supplied a new-token proof: %+v %v", a, err)
	}
}

func TestGitHubAuthorityProofPublicationDeletesSupersededAndExpiredProofs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	_, reader := githubAuthorityConnection(t, database)
	cache := GitHubSnippets{Pool: database.Pool}
	const repo = "acme/widgets"
	publishProof := func(key string) {
		t.Helper()
		claim, won, err := cache.Claim(t.Context(), repo, key)
		if err != nil || !won {
			t.Fatalf("claim: %v %v", won, err)
		}
		proofKey := reader.Key
		result := GitHubPublication{RepositoryID: 3130,
			Decision: &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
			Reader:   &proofKey, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt}}
		if ok, err := cache.Publish(t.Context(), claim, result); err != nil || !ok {
			t.Fatalf("publish the proof at token generation %d: %v %v", proofKey.TokenGeneration, ok, err)
		}
	}
	publishProof("proof at token 3")
	githubAuthorityExec(t, database, `update github_connections set token_generation = token_generation + 1 where subject = $1`, reader.Key.Subject)
	reader.Key.TokenGeneration++
	githubAuthorityExec(t, database, `insert into github_reader_proofs
		(issuer,subject,github_user_id,connection_generation,token_generation,repository,repository_generation,granted,validated_at)
		values ($1,'bob',20,1,1,$2,0,true,clock_timestamp()),
		($1,'bob',20,1,1,'acme/other',0,true,clock_timestamp() - make_interval(secs => $3))`,
		reader.Key.Issuer, repo, (githubauthority.ProofLifetime + time.Second).Seconds())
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
	database := openTestStore(t)
	cache := GitHubSnippets{Pool: database.Pool}
	const repo = "acme/widgets"
	var wg sync.WaitGroup
	type answer struct {
		claim GitHubReadClaim
		won   bool
		err   error
	}
	answers := make(chan answer, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, won, err := cache.Claim(t.Context(), repo, "file")
			answers <- answer{c, won, err}
		}()
	}
	wg.Wait()
	close(answers)
	var first GitHubReadClaim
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
	githubAuthorityExec(t, database, `update github_read_claims set lease_until = now() where read_key = 'file'`)
	second, won, err := cache.Claim(t.Context(), repo, "file")
	if err != nil || !won {
		t.Fatalf("replacement claim: %v %v", won, err)
	}
	publication := GitHubPublication{Files: []GitHubFile{{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "new"}}}
	if ok, err := cache.Publish(t.Context(), second, publication); err != nil || !ok {
		t.Fatalf("winner publish: %v %v", ok, err)
	}
	publication.Files[0].Content = "old"
	if ok, err := cache.Publish(t.Context(), first, publication); err != nil || ok {
		t.Fatalf("dead claimant published: %v %v", ok, err)
	}
	file, held, err := cache.File(t.Context(), repo, publication.Files[0].Commit, "main.go")
	if err != nil || !held || file.Content != "new" {
		t.Fatalf("shared bytes overwritten: %+v %v %v", file, held, err)
	}
}

func TestGitHubAuthoritySharedCacheBoundsAndRefLifetime(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	cache := GitHubSnippets{Pool: database.Pool}
	const repo = "acme/widgets"
	claim, won, err := cache.Claim(t.Context(), repo, "bounds")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	at := databaseNow(t, database.Pool)
	files := make([]GitHubFile, 34)
	for i := range files {
		files[i] = GitHubFile{Commit: strings.Repeat("a", 40), Path: fmt.Sprintf("%d.go", i), Content: strings.Repeat("x", 1<<20)}
	}
	if ok, err := cache.Publish(t.Context(), claim, GitHubPublication{Files: files, Blob: "main/0.go", ResolvedAt: at}); err != nil || !ok {
		t.Fatalf("publish: %v %v", ok, err)
	}
	var charge int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(charge),0) from github_snippet_files where not undrawable`).Scan(&charge); err != nil {
		t.Fatal(err)
	}
	if charge > GitHubSnippetFilesBytes {
		t.Fatalf("shared file cache charge %d exceeds GitHubSnippetFilesBytes, %d", charge, GitHubSnippetFilesBytes)
	}
	claim, won, err = cache.Claim(t.Context(), repo, "ref")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	if ok, err := cache.Publish(t.Context(), claim, GitHubPublication{Files: []GitHubFile{{Commit: strings.Repeat("b", 40), Path: "new.go", Content: "new"}}, Blob: "main/new.go", ResolvedAt: at}); err != nil || !ok {
		t.Fatalf("publish ref: %v %v", ok, err)
	}
	if _, _, held, err := cache.Ref(t.Context(), repo, "main/new.go", at.Add(GitHubSnippetBranchFresh-time.Nanosecond)); err != nil || !held {
		t.Fatalf("fresh ref lost: %v %v", held, err)
	}
	if _, _, held, err := cache.Ref(t.Context(), repo, "main/new.go", at.Add(GitHubSnippetBranchFresh)); err != nil || held {
		t.Fatalf("ref valid at equality: %v %v", held, err)
	}
}

func TestARequestThatDisconnectsGitHubDeletesItsPersonsProofs(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := gitHubSnippetsClosedToRequests(t)
	githubAuthorityExec(t, database, `alter table github_connections disable row level security`)
	claim, won, err := cache.Claim(ctx, "acme/widgets", "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	if published, err := cache.Publish(ctx, claim, GitHubPublication{
		Reader: &reader.Key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
	}); err != nil || !published {
		t.Fatalf("publish the proof: %t %v", published, err)
	}
	connections := NewGitHubConnections(cache.Pool, testSigningKey)
	person := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	want := func(when string, state string, proofs int) {
		t.Helper()
		var stored string
		if err := database.Pool.QueryRow(t.Context(), `select state from github_connections`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if rows := countGitHubSnippetRows(t, t.Context(), database.Pool); stored != state || rows.proofs != proofs {
			t.Errorf("%s the account is %s with %d proofs, want %s with %d", when, stored, rows.proofs, state, proofs)
		}
	}
	if _, err := connections.Unlink(ctx, person, nil); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Errorf("a route without the rule disconnects the account: %v", err)
	}
	want("after the refused disconnect", "connected", 1)
	if _, err := connections.Unlink(WithOwnerRules(ctx, "DELETE /me/github-account", []OwnerRule{OwnerEndsGitHubReaderProofs}), person, nil); err != nil {
		t.Error(err)
	}
	want("after the disconnect", "unlinked", 0)
}
