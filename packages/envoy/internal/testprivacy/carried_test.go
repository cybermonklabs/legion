//go:build privacyharness

package testprivacy

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMintLedgerUsesOneHourExceptNamedCarriedArms(t *testing.T) {
	p, _ := fixturePeer(t)
	client := p.Client()
	defer client.CloseIdleConnections()
	control := controlClient(t)
	jwt := jwtFor(t, p)
	mint := func() string {
		answer := request(t, client, "POST", "https://api.github.com/app/installations/7/access_tokens", jwt, `{"permissions":{"contents":"read"},"repositories":["widgets"]}`, 201)
		return answer["token"].(string)
	}
	mint()
	p.mu.Lock()
	first := p.mints[0]
	p.mu.Unlock()
	if first.ExpiresAt.Sub(first.At) != time.Hour || first.InstallationID != 7 || first.App != "implement" || first.AppID != 101 || first.Owner != "acme" || len(first.Repositories) != 1 || first.Repositories[0] != "widgets" {
		t.Fatal("default mint ledger does not describe the actual mint")
	}
	for _, variant := range []string{"withdrawn", "unreadable"} {
		request(t, control, "POST", p.Ready().ControlURL+"/faults/mint", "", `{"arm":"carried-`+variant+`","carried":"`+variant+`","lifetime_seconds":360,"distinct_tokens":true}`, 200)
		one, two := mint(), mint()
		if one == two {
			t.Fatal("carried mints reused their credential")
		}
		p.mu.Lock()
		last := p.mints[len(p.mints)-1]
		p.mu.Unlock()
		if last.ExpiresAt.Sub(last.At) != 6*time.Minute || last.Arm != "carried-"+variant || last.CredentialHash != credentialHash(two) {
			t.Fatal("carried mint ledger lost arm, expiry or credential correlation")
		}
	}
	request(t, control, "POST", p.Ready().ControlURL+"/faults/mint", "", `{"arm":"ordinary","lifetime_seconds":360,"distinct_tokens":true}`, 400)
	request(t, control, "POST", p.Ready().ControlURL+"/faults/mint", "", `{"arm":"ordinary"}`, 200)
	mint()
	p.mu.Lock()
	last := p.mints[len(p.mints)-1]
	p.mu.Unlock()
	if last.ExpiresAt.Sub(last.At) != time.Hour {
		t.Fatal("ordinary arm inherited carried lifetime")
	}
	assertEvidenceSafe(t, p)
}

func TestCarriedReceivePackRecordsReceiptCompletionAndEarlyDisconnect(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		name := "completion"
		if disconnect {
			name = "early disconnect"
		}
		t.Run(name, func(t *testing.T) {
			p, _ := fixturePeer(t)
			client := p.Client()
			defer client.CloseIdleConnections()
			control := controlClient(t)
			request(t, control, "POST", p.Ready().ControlURL+"/faults/mint", "", `{"arm":"carried-positive","carried":"withdrawn","lifetime_seconds":360,"distinct_tokens":true}`, 200)
			mint := request(t, client, "POST", "https://api.github.com/app/installations/7/access_tokens", jwtFor(t, p), `{"permissions":{"contents":"read"},"repositories":["widgets"]}`, 201)
			token := mint["token"].(string)
			request(t, control, "POST", p.Ready().ControlURL+"/faults/receive-pack", "", `{"repository":"acme/widgets","nonce":"nonce-one","arm":"carried-positive"}`, 201)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r, err := http.NewRequestWithContext(ctx, "POST", "https://github.com/acme/widgets.git/git-receive-pack", strings.NewReader("observation"))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("X-Privacy-Nonce", "nonce-one")
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			reader := bufio.NewReader(response.Body)
			first, err := reader.ReadString('\n')
			if err != nil || first != "privacy-first:nonce-one\n" {
				t.Fatal("upstream did not flush the first response chunk")
			}
			p.mu.Lock()
			held := p.held["nonce-one"]
			hash, received, completed, expiry, count := held.CredentialHash, held.ReceivedAt, held.CompletedAt, held.ExpiresAt, held.Requests
			p.mu.Unlock()
			if hash != credentialHash(token) || received.IsZero() || !completed.IsZero() || !expiry.After(time.Now()) || count != 1 {
				t.Fatal("receipt was missing, early-complete or uncorrelated")
			}
			if disconnect {
				cancel()
				_ = response.Body.Close()
			} else {
				request(t, control, "POST", p.Ready().ControlURL+"/faults/receive-pack/release", "", `{"nonce":"nonce-one"}`, 200)
				last, err := io.ReadAll(reader)
				if err != nil || string(last) != "privacy-final:nonce-one\n" {
					t.Fatal("held response did not finish with the final marker")
				}
			}
			ended := testwait.Until(t, "upstream records completion or early disconnect", func() (heldReceivePack, bool) {
				p.mu.Lock()
				defer p.mu.Unlock()
				observed := *p.held["nonce-one"]
				return observed, !observed.CompletedAt.IsZero() || !observed.DisconnectedAt.IsZero()
			})
			p.mu.Lock()
			mintCount := len(p.mints)
			p.mu.Unlock()
			if ended.Requests != 1 || mintCount != 1 {
				t.Fatal("observation replaced the request or minted another token")
			}
			if disconnect {
				if ended.DisconnectedAt.IsZero() || !ended.CompletedAt.IsZero() || !ended.ReleasedAt.IsZero() {
					t.Fatal("early disconnect was not recorded before barrier release")
				}
			} else if ended.CompletedAt.IsZero() || !ended.DisconnectedAt.IsZero() || ended.ReleasedAt.IsZero() || ended.CompletedAt.Before(ended.ReleasedAt) {
				t.Fatal("completion was not recorded after barrier release")
			}
			if err = p.Err(); err != nil {
				t.Fatal(err)
			}
			assertEvidenceSafe(t, p)
		})
	}
}
