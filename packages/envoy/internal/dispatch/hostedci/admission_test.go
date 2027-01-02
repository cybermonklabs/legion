package hostedci

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

type claimCase struct {
	Name           string            `json:"name"`
	Audience       string            `json:"audience"`
	Expired        bool              `json:"expired"`
	UnpublishedKey bool              `json:"unpublished_key"`
	Claims         map[string]string `json:"claims"`
	Admit          string            `json:"admit"`
	Refuse         string            `json:"refuse"`
	Token          string            `json:"token"`
}

type claimFixture struct {
	Audience string          `json:"audience"`
	Grants   json.RawMessage `json:"grants"`
	Cases    []claimCase     `json:"cases"`
}

func readClaimFixture(t *testing.T) (claimFixture, []Grant) {
	t.Helper()
	raw, err := os.ReadFile("testdata/main_job_claims.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture claimFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	grants, err := ParseGrants(string(fixture.Grants))
	if err != nil {
		t.Fatalf("the fixture's grants are refused: %v", err)
	}
	return fixture, grants
}

func mintCase(t *testing.T, issuer *oidctest.Issuer, signing *oidctest.Key, audience string, row claimCase) string {
	t.Helper()
	if row.Audience != "" {
		audience = row.Audience
	}
	claims := issuer.Claims("repo:"+row.Claims["repository"]+":ref:"+row.Claims["ref"], audience)
	for name, value := range row.Claims {
		claims[name] = value
	}
	if row.Expired {
		claims["iat"] = time.Now().Add(-3 * time.Hour).Unix()
		claims["exp"] = time.Now().Add(-2 * time.Hour).Unix()
	}
	if row.UnpublishedKey {
		signing = oidctest.NewKey(t, "unpublished")
	}
	return issuer.Mint(t, signing, claims)
}

func TestEachMainJobClaimCaseIsAdmittedOrRefusedAsItsFixtureSays(t *testing.T) {
	t.Parallel()
	fixture, grants := readClaimFixture(t)
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "hosted")
	admission := NewAdmission(oidc.NewLazyVerifier(issuer.URL(), fixture.Audience), grants)
	for _, row := range fixture.Cases {
		t.Run(row.Name, func(t *testing.T) {
			if n := btoi(row.Admit != "") + btoi(row.Refuse != "") + btoi(row.Token != ""); n != 1 {
				t.Fatalf("the case names %d outcomes, want one of admit, refuse and token", n)
			}
			caller, err := admission.Admit(t.Context(), mintCase(t, issuer, signing, fixture.Audience, row))
			var rule *RuleRefusal
			var token *TokenRefusal
			switch {
			case row.Admit != "":
				if err != nil {
					t.Fatalf("Admit refused the token: %v", err)
				}
				if caller.Grant.Name != row.Admit {
					t.Fatalf("Admit admitted the token under %q, want %q", caller.Grant.Name, row.Admit)
				}
				wantRepository := strings.ToLower(row.Claims["repository"])
				if caller.Repository != wantRepository || caller.RepositoryID != row.Claims["repository_id"] ||
					caller.RunID != row.Claims["run_id"] || caller.RunAttempt != row.Claims["run_attempt"] {
					t.Errorf("Admit = %+v, want the token's lower-case repository %s, its repository id, run id and attempt", caller, wantRepository)
				}
			case row.Refuse != "":
				if !errors.As(err, &rule) {
					t.Fatalf("Admit = %+v, %v, want a refusal by the rule %s", caller, err, row.Refuse)
				}
				if rule.Rule != row.Refuse {
					t.Fatalf("Admit refused the token by the rule %s, want %s", rule.Rule, row.Refuse)
				}
			default:
				if !errors.As(err, &token) {
					t.Fatalf("Admit = %+v, %v, want the token refused (%s)", caller, err, row.Token)
				}
				if token.Reason != row.Token {
					t.Fatalf("Admit refused the token for %s, want %s", token.Reason, row.Token)
				}
			}
		})
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestTheClaimFixtureRefusesByEveryRuleAndEachEventNoGrantMayList(t *testing.T) {
	t.Parallel()
	fixture, _ := readClaimFixture(t)
	refusedBy := map[string]bool{}
	refusedEvents := map[string]bool{}
	tokens := map[string]bool{}
	admitted := 0
	for _, row := range fixture.Cases {
		switch {
		case row.Refuse != "":
			refusedBy[row.Refuse] = true
			refusedEvents[row.Claims["event_name"]] = true
		case row.Token != "":
			tokens[row.Token] = true
		default:
			admitted++
		}
	}
	for _, rule := range append(slices.Clone(grantRules), RuleRun) {
		if !refusedBy[rule] {
			t.Errorf("no case of the fixture is refused by the rule %s", rule)
		}
	}
	for _, event := range []string{"pull_request", "pull_request_target", "merge_group", "workflow_run"} {
		if !refusedEvents[event] {
			t.Errorf("no case of the fixture refuses a %s token", event)
		}
	}
	for _, reason := range []string{"audience", "expired", "signature"} {
		if !tokens[reason] {
			t.Errorf("no case of the fixture refuses a token for %s", reason)
		}
	}
	if admitted == 0 {
		t.Error("no case of the fixture is admitted, so a refusal of every token would pass")
	}
}

func TestAdmitAnswersIssuerUnavailableWhileDiscoveryFails(t *testing.T) {
	t.Parallel()
	fixture, grants := readClaimFixture(t)
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "hosted")
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	admission := NewAdmission(oidc.NewLazyVerifier(issuer.URL(), fixture.Audience), grants)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := admission.Admit(ctx, mintCase(t, issuer, signing, fixture.Audience, fixture.Cases[0]))
	if !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Admit = %v, want ErrIssuerUnavailable", err)
	}
	var token *TokenRefusal
	if errors.As(err, &token) {
		t.Fatalf("Admit refused the token (%s) although it could not judge it", token.Reason)
	}
}

func TestAdmitRefusesEveryTokenWithNoGrantOrNoVerifier(t *testing.T) {
	t.Parallel()
	fixture, grants := readClaimFixture(t)
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "hosted")
	raw := mintCase(t, issuer, signing, fixture.Audience, fixture.Cases[0])
	for name, admission := range map[string]*Admission{
		"no grant":    NewAdmission(oidc.NewLazyVerifier(issuer.URL(), fixture.Audience), nil),
		"no verifier": NewAdmission(nil, grants),
		"nil":         nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if admission.Configured() {
				t.Error("Configured = true")
			}
			_, err := admission.Admit(t.Context(), raw)
			var rule *RuleRefusal
			if !errors.As(err, &rule) || rule.Rule != RuleConfigured {
				t.Fatalf("Admit = %v, want the refusal %s", err, RuleConfigured)
			}
		})
	}
}

func TestMatchRefusesATokenThatTwoGrantsAdmit(t *testing.T) {
	t.Parallel()
	fixture, grants := readClaimFixture(t)
	twin := grants[0]
	twin.Name = "envoy-twin"
	var claims Claims
	raw, err := json.Marshal(fixture.Cases[0].Claims)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if grant, err := Match(claims, grants); err != nil || grant.Name != "envoy" {
		t.Fatalf("control: Match = %+v, %v, want the envoy grant", grant, err)
	}
	_, err = Match(claims, append(slices.Clone(grants), twin))
	var rule *RuleRefusal
	if !errors.As(err, &rule) || rule.Rule != RuleOneGrant {
		t.Fatalf("Match = %v, want the refusal %s", err, RuleOneGrant)
	}
}

func TestMatchRefusesAnEventOtherThanPushScheduleAndWorkflowDispatchThatAGrantLists(t *testing.T) {
	t.Parallel()
	fixture, grants := readClaimFixture(t)
	var claims Claims
	raw, err := json.Marshal(fixture.Cases[0].Claims)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if grant, err := Match(claims, grants); err != nil || grant.Name != "envoy" {
		t.Fatalf("control: Match of the envoy push token = %+v, %v, want the envoy grant", grant, err)
	}
	events := []string{"workflow_run", "repository_dispatch", "pull_request"}
	listing := grants[0]
	listing.Events = append(slices.Clone(listing.Events), events...)
	for _, event := range events {
		claims.EventName = event
		_, err := Match(claims, []Grant{listing})
		var rule *RuleRefusal
		if !errors.As(err, &rule) || rule.Rule != RuleEventName {
			t.Errorf("Match of a %s token under a grant that lists %s = %v, want the refusal %s", event, event, err, RuleEventName)
		}
	}
}

func TestARuleRefusalNamesTheRuleAndNoClaimValue(t *testing.T) {
	t.Parallel()
	fixture, grants := readClaimFixture(t)
	for _, row := range fixture.Cases {
		if row.Refuse == "" {
			continue
		}
		var claims Claims
		raw, _ := json.Marshal(row.Claims)
		if err := json.Unmarshal(raw, &claims); err != nil {
			t.Fatal(err)
		}
		_, err := Match(claims, grants)
		if err == nil {
			if row.Refuse != RuleRun {
				t.Errorf("%s: Match admitted the token", row.Name)
			}
			continue
		}
		for name, value := range row.Claims {
			if len(value) > 6 && strings.Contains(err.Error(), value) {
				t.Errorf("%s: the refusal %q names the claim %s's value", row.Name, err, name)
			}
		}
	}
}
