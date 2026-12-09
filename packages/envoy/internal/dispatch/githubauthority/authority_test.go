package githubauthority

import (
	"testing"
	"time"
)

func TestGitHubAuthorityTransitions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	public := Decision{Visibility: Public, DecidedAt: now, Generation: 7}
	private := Decision{Visibility: Private, DecidedAt: now, Generation: 7}
	reader := Reader{Linked: true, TokenExpiresAt: now.Add(2 * time.Hour)}
	proof := Proof{Granted: true, MadeAt: now}
	for _, row := range []struct {
		name  string
		state State
		want  Verdict
	}{
		{"no decision", State{Now: now, Generation: 7}, AskVisibility},
		{"public machine", State{Now: now, Generation: 7, Decision: &public}, Serve},
		{"private machine", State{Now: now, Generation: 7, Decision: &private}, Deny},
		{"unlinked browser", State{Now: now, Generation: 7, Decision: &private, Reader: Reader{}}, Deny},
		{"linked without proof", State{Now: now, Generation: 7, Decision: &private, Reader: reader}, AskProof},
		{"linked with proof", State{Now: now, Generation: 7, Decision: &private, Reader: reader, Proof: &proof}, Serve},
		{"expired proof at equality", State{Now: now.Add(time.Hour), Generation: 7, Decision: &private, Reader: reader, Proof: &proof}, AskProof},
		{"expired visibility at equality", State{Now: now.Add(24 * time.Hour), Generation: 7, Decision: &public}, AskVisibility},
		{"invalidated visibility", State{Now: now, Generation: 8, Decision: &public}, AskVisibility},
		{"missing visibility", State{Now: now, Generation: 7, Decision: &Decision{DecidedAt: now, Generation: 7}}, Deny},
		{"null retry equality", State{Now: now.Add(time.Minute), Generation: 7, Decision: &Decision{DecidedAt: now, Generation: 7}}, AskVisibility},
		{"reader denial", State{Now: now, Generation: 7, Decision: &private, Reader: reader, Proof: &Proof{MadeAt: now}}, Deny},
		{"reader retry equality", State{Now: now.Add(time.Minute), Generation: 7, Decision: &private, Reader: reader, Proof: &Proof{MadeAt: now}}, AskProof},
		{"expired token equality", State{Now: now.Add(2 * time.Hour), Generation: 7, Decision: &private, Reader: reader, Proof: &proof}, Deny},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, _ := Judge(row.state)
			if got != row.want {
				t.Fatalf("Judge = %s, want %s", got, row.want)
			}
		})
	}
}

func TestGitHubAuthorityCacheHitsKeepOriginalTimes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	decision := Decision{Visibility: Internal, DecidedAt: at, Generation: 3}
	proof := Proof{Granted: true, MadeAt: at}
	state := State{Now: at.Add(50 * time.Minute), Generation: 3, Decision: &decision,
		Reader: Reader{Linked: true, TokenExpiresAt: at.Add(55 * time.Minute)}, Proof: &proof}
	for range 3 {
		verdict, grant := Judge(state)
		if verdict != Serve || grant.Validity(state.Now) != 5*time.Minute || grant.VisibilityDecidedAt != at || grant.ProofMadeAt != at {
			t.Fatalf("hit renewed or lost original evidence: %s, %+v", verdict, grant)
		}
	}
}

func TestGitHubAuthorityProofKeysSeparateEveryGeneration(t *testing.T) {
	t.Parallel()
	base := ProofKey{ReaderKey: ReaderKey{Issuer: "issuer-a", Subject: "alice", GitHubUserID: 10, ConnectionGeneration: 2, TokenGeneration: 3}, Repository: "acme/repo", RepositoryGeneration: 4}
	keys := map[ProofKey]bool{base: true}
	for _, change := range []func(*ProofKey){
		func(k *ProofKey) { k.Issuer = "issuer-b" },
		func(k *ProofKey) { k.Subject = "bob" },
		func(k *ProofKey) { k.GitHubUserID++ },
		func(k *ProofKey) { k.ConnectionGeneration++ },
		func(k *ProofKey) { k.TokenGeneration++ },
		func(k *ProofKey) { k.Repository = "acme/another" },
		func(k *ProofKey) { k.RepositoryGeneration++ },
	} {
		key := base
		change(&key)
		if keys[key] {
			t.Fatalf("changed proof key is shared: %+v", key)
		}
		keys[key] = true
	}
}
