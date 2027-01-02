package envoy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testport"
)

const (
	mintedAccount  = "dispatch-cipher@example-project.iam.gserviceaccount.com"
	mintedAudience = "https://dispatch-listener.example"
)

func mintedClient(listener string, iam *ciphertokentest.IAMStand) *Client {
	identity := MintedIdentity{Account: mintedAccount, Audience: mintedAudience, IAMCredentialsURL: iam.Server.URL}
	return New(listener, WithMintedIdentity(identity), WithToken("shared"))
}

func TestDispatchsMintedIdentityIsTheTokenGenerateIdTokenMintsForItsAccountAndAudience(t *testing.T) {
	ciphertokentest.NewMetadataStand(t)
	marked := SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "reviewer"}

	t.Run("sends for a role are made on the minted token, minted once and held", func(t *testing.T) {
		iam := ciphertokentest.NewIAMStand(t)
		minted := accountToken(t, mintedAccount, time.Now().Add(time.Hour))
		iam.AnswersToken(minted)
		stand := &sendStand{}
		listener := httptest.NewServer(http.HandlerFunc(stand.serve))
		defer listener.Close()
		client := mintedClient(listener.URL, iam)
		for range 2 {
			if _, err := client.Send(context.Background(), marked); err != nil {
				t.Fatalf("a send for a role on the minted identity: %v", err)
			}
		}
		if got := stand.taken(); len(got) != 2 || got[0].authorization != "Bearer "+minted || got[0].role != "reviewer" || got[1].authorization != "Bearer "+minted {
			t.Fatalf("the listener was called %+v, want two sends on the minted token, marked reviewer", got)
		}
		requests := iam.Requests()
		if len(requests) != 1 {
			t.Fatalf("IAM Credentials got %d requests over two sends, want the one mint", len(requests))
		}
		mint := requests[0]
		if want := "/v1/projects/-/serviceAccounts/" + mintedAccount + ":generateIdToken"; mint.Method != http.MethodPost || mint.Path != want {
			t.Errorf("the mint was %s %s, want POST %s", mint.Method, mint.Path, want)
		}
		if mint.Body["audience"] != mintedAudience || mint.Body["includeEmail"] != true {
			t.Errorf("the mint asked %v, want the audience %s with includeEmail", mint.Body, mintedAudience)
		}
		if want := "Bearer " + ciphertokentest.MetadataAccessBearer; mint.Authorization != want {
			t.Errorf("the mint carried Authorization %q, want the machine's own access token %q", mint.Authorization, want)
		}
	})

	t.Run("a token the listener refuses is minted again for the second try", func(t *testing.T) {
		iam := ciphertokentest.NewIAMStand(t)
		first, second := accountToken(t, mintedAccount, time.Now().Add(time.Hour)), accountToken(t, mintedAccount, time.Now().Add(2*time.Hour))
		iam.AnswersToken(first)
		stand := &sendStand{}
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+first {
				iam.AnswersToken(second)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
				return
			}
			stand.serve(w, r)
		}))
		defer listener.Close()
		if _, err := mintedClient(listener.URL, iam).Send(context.Background(), marked); err != nil {
			t.Fatalf("a send whose first minted token the listener refused: %v", err)
		}
		if got := stand.taken(); len(got) != 1 || got[0].authorization != "Bearer "+second {
			t.Fatalf("the listener took %+v, want the send on the token minted after the refusal", got)
		}
		if got := len(iam.Requests()); got != 2 {
			t.Fatalf("IAM Credentials got %d requests, want a mint before each try", got)
		}
	})

	t.Run("a refused mint fails the send as ErrAccountToken and makes no call", func(t *testing.T) {
		iam := ciphertokentest.NewIAMStand(t)
		iam.AnswersStatus(http.StatusForbidden, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`)
		stand := &sendStand{}
		listener := httptest.NewServer(http.HandlerFunc(stand.serve))
		defer listener.Close()
		_, err := mintedClient(listener.URL, iam).Send(context.Background(), marked)
		if !errors.Is(err, ErrAccountToken) || errors.Is(err, ErrNoListenerIdentity) || !strings.Contains(err.Error(), mintedAccount) || !strings.Contains(err.Error(), mintedAudience) {
			t.Fatalf("a send whose mint IAM refused = %v, want ErrAccountToken naming the account and the audience", err)
		}
		if got := stand.taken(); len(got) != 0 {
			t.Fatalf("the listener was called %+v with no token minted, want no call", got)
		}
	})

	t.Run("a machine with no metadata server refuses to start, naming the setting", func(t *testing.T) {
		t.Setenv(googleidentity.MetadataHostVar, testport.Refused(t))
		err := CheckGoogleIdentity(context.Background(), config.DispatchIDTokenAccountEnvVar)
		if !errors.Is(err, googleidentity.ErrNoMetadataServer) || !strings.Contains(err.Error(), config.DispatchIDTokenAccountEnvVar) {
			t.Fatalf("the start-time check with no metadata server = %v, want ErrNoMetadataServer naming %s", err, config.DispatchIDTokenAccountEnvVar)
		}
	})
}
