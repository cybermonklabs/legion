package githubapp

import (
	"context"
	"testing"
	"time"
)

// RepositoryTokenWithReads answers whether the token it hands out holds Commit statuses and
// whether it holds Actions from the permissions GitHub's mint named for that very token, and never
// from the installation lookup, which is cached separately. The answer is kept with the token, so a
// second call mints nothing and answers the same, and RepositoryToken hands out the same token. The
// mint of an installation without Commit statuses or Actions does not ask for it: GitHub refuses a
// mint whole when it asks for a permission the installation lacks. An installation that grants
// Actions at write is asked Actions at read, and its token holds them.
func TestRepositoryTokenWithReadsAnswersTheTokensOwnPermissions(t *testing.T) {
	for _, tc := range []struct {
		name string
		// granted is the installation's grant beside contents and metadata at read, and token what
		// GitHub's mint answers the token holds.
		granted, token map[string]string
		// asked is the one mint body the call sends, "" where the row does not read it.
		asked string
		want  TokenReads
	}{
		{"the token holds statuses at read", map[string]string{"statuses": "read"},
			map[string]string{"contents": "read", "metadata": "read", "statuses": "read"}, "", TokenReads{Statuses: true}},
		{"the installation holds statuses and the token does not", map[string]string{"statuses": "read"},
			map[string]string{"contents": "read", "metadata": "read"}, "", TokenReads{}},
		{"the installation and token lack statuses", nil,
			map[string]string{"contents": "read", "metadata": "read"}, `{"permissions":{"contents":"read","metadata":"read"}}`, TokenReads{}},
		{"the token names statuses at none", map[string]string{"statuses": "read"},
			map[string]string{"contents": "read", "metadata": "read", "statuses": "none"}, "", TokenReads{}},
		{"the token answer names no permissions", map[string]string{"actions": "read", "statuses": "read"}, nil, "", TokenReads{}},
		{"Actions read: the token holds Actions at read", map[string]string{"actions": "read"},
			map[string]string{"actions": "read", "contents": "read", "metadata": "read"},
			`{"permissions":{"actions":"read","contents":"read","metadata":"read"}}`, TokenReads{Actions: true}},
		{"Actions write: the installation grants Actions at write, and the token holds them at read", map[string]string{"actions": "write"},
			map[string]string{"actions": "read", "contents": "read", "metadata": "read"},
			`{"permissions":{"actions":"read","contents":"read","metadata":"read"}}`, TokenReads{Actions: true}},
		{"Actions none: the installation and token hold no Actions", map[string]string{"actions": "none"},
			map[string]string{"contents": "read", "metadata": "read"}, `{"permissions":{"contents":"read","metadata":"read"}}`, TokenReads{}},
		{"the installation holds Actions and the token does not", map[string]string{"actions": "read"},
			map[string]string{"contents": "read", "metadata": "read"}, "", TokenReads{}},
		{"the token names Actions at none", map[string]string{"actions": "read"},
			map[string]string{"actions": "none", "contents": "read", "metadata": "read"}, "", TokenReads{}},
		{"the token holds both", map[string]string{"actions": "read", "statuses": "read"},
			map[string]string{"actions": "read", "contents": "read", "metadata": "read", "statuses": "read"},
			`{"permissions":{"actions":"read","contents":"read","metadata":"read","statuses":"read"}}`, TokenReads{Statuses: true, Actions: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			granted := map[string]string{"contents": "read", "metadata": "read"}
			for permission, access := range tc.granted {
				granted[permission] = access
			}
			fake := &fakeGitHub{
				t:                   t,
				installations:       map[string]string{"acme/web": "read"},
				installationID:      4,
				tokenExpiresAt:      time.Now().Add(time.Hour),
				installationGranted: granted,
				tokenPermissions:    tc.token,
			}
			client := newTestClient(t, fake)
			ctx := context.Background()

			token, reads, err := client.RepositoryTokenWithReads(ctx, "acme", "web")
			if err != nil || token == "" || reads != tc.want {
				t.Fatalf("RepositoryTokenWithReads(acme/web) = (%q, %+v, %v), want a token and %+v", token, reads, err, tc.want)
			}
			if tc.asked != "" && (len(fake.tokenBodies) != 1 || fake.tokenBodies[0] != tc.asked) {
				t.Fatalf("the access_tokens bodies = %q, want exactly %s", fake.tokenBodies, tc.asked)
			}
			again, readsAgain, err := client.RepositoryTokenWithReads(ctx, "acme", "web")
			if err != nil || again != token || readsAgain != reads {
				t.Fatalf("the second call = (%q, %+v, %v), want the cached (%q, %+v)", again, readsAgain, err, token, reads)
			}
			plain, err := client.RepositoryToken(ctx, "acme", "web")
			if err != nil || plain != token {
				t.Fatalf("RepositoryToken(acme/web) = (%q, %v), want the same token %q", plain, err, token)
			}
			if fake.tokenMints != 1 {
				t.Fatalf("token mints: got %d, want 1: every call is answered from the one cached token", fake.tokenMints)
			}
		})
	}

	// A token keeps its own grant until it is minted again, regardless of later mint responses.
	t.Run("a later mint holds statuses and Actions", func(t *testing.T) {
		fake := &fakeGitHub{
			t:                   t,
			installations:       map[string]string{"acme/web": "read"},
			installationID:      4,
			tokenExpiresAt:      time.Now().Add(time.Hour),
			installationGranted: map[string]string{"actions": "read", "contents": "read", "metadata": "read", "statuses": "read"},
			tokenPermissions:    map[string]string{"contents": "read", "metadata": "read"},
		}
		client := newTestClient(t, fake)
		ctx := context.Background()
		if _, reads, err := client.RepositoryTokenWithReads(ctx, "acme", "web"); err != nil || reads != (TokenReads{}) {
			t.Fatalf("before the grant: reads %+v, err %v; want none", reads, err)
		}
		fake.tokenPermissions = map[string]string{"actions": "read", "contents": "read", "metadata": "read", "statuses": "read"}
		if _, reads, err := client.RepositoryTokenWithReads(ctx, "acme", "web"); err != nil || reads != (TokenReads{}) {
			t.Fatalf("the token minted before the grant: reads %+v, err %v; want none, as its own mint said", reads, err)
		}
		// Age the cached entry rather than the clock, as TestTokenCachesUntilNearExpiry does.
		client.mu.Lock()
		aged := client.tokens[4]
		aged.expires = client.now().Add(4 * time.Minute)
		client.tokens[4] = aged
		client.mu.Unlock()
		if _, reads, err := client.RepositoryTokenWithReads(ctx, "acme", "web"); err != nil || reads != (TokenReads{Statuses: true, Actions: true}) {
			t.Fatalf("the token minted after the grant: reads %+v, err %v; want Commit statuses and Actions", reads, err)
		}
		if fake.tokenMints != 2 {
			t.Fatalf("token mints: got %d, want 2", fake.tokenMints)
		}
	})
}
