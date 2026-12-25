package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const mergedRepairDelivery = `{"action":"closed","number":20,"repository":{"full_name":"example/sample"},"pull_request":{"number":20,"state":"closed","merged":true,"merged_at":"2020-01-02T03:04:05Z","merge_commit_sha":"0123456789abcdef0123456789abcdef01234567","merged_by":{"login":"example-user"},"base":{"repo":{"full_name":"EXAMPLE/Sample"}},"body":null}}`

func repairDeliveryWithBody(t *testing.T, body string) []byte {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.Replace(mergedRepairDelivery, `"body":null`, `"body":`+string(raw), 1))
}

func publishRepairDelivery(t *testing.T, secret, event string, raw []byte, publisher Publisher, options ...GitHubOption) int {
	t.Helper()
	handler := GitHubHandler(secret, "", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), options...)
	return serveSigned(handler, event, "repair-delivery", raw, "", "").Code
}

func receivedRepairEnvelope(t *testing.T, event string, raw []byte) contracts.Envelope {
	t.Helper()
	publisher := &bodyPublisher{maxPayload: 1 << 20}
	status := publishRepairDelivery(t, "s", event, raw, publisher, WithBodies(true))
	if status != http.StatusOK || len(publisher.published) != 1 {
		t.Fatalf("HTTP %d, published %d envelopes, want 200 and one", status, len(publisher.published))
	}
	return publisher.published[0]
}

func checkRepairFields(t *testing.T, item contracts.Envelope, kind string, number int64) []byte {
	t.Helper()
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	fields := bodyObject(t, raw)
	for key, want := range map[string]string{
		"repair_declaration_version":   "1",
		"repair_declaration_kind":      strconv.Quote(kind),
		"repair_declaration_pr_number": strconv.FormatInt(number, 10),
	} {
		value, exists := fields[key]
		if kind == "" {
			if exists {
				t.Errorf("%s = %s, want absent", key, value)
			}
		} else if string(value) != want {
			t.Errorf("%s = %s, want %s", key, value, want)
		}
	}
	return raw
}

func TestGitHubRepairDeclarationsInNestedMarkdown(t *testing.T) {
	t.Parallel()
	const orderedInItem = "- a <!--\n  2) example\nReverts #1\n-->"
	for i, row := range []struct{ body, kind string }{
		{"Original", ""},
		{orderedInItem, ""},
		{"- a <!--\n  * \nReverts #1\n-->", ""},
		{"1. a <!--\n   3. example\nReverts #1\n-->", ""},
		{"> q <!--\n> 2) example\nReverts #1\n-->", ""},
		{orderedInItem + "\n\nFixes https://github.com/example/sample/pull/1", "fix"},
		{"- a <!--\n2) example\nReverts #1\n-->", "revert"},
		{"Reverts #1", "revert"},
		{"Note <!--\n2) example\nReverts #1\n-->", ""},
		{"Note <!--\n1) example\nReverts #1\n-->", "revert"},
	} {
		t.Run(strconv.Itoa(i+1), func(t *testing.T) {
			t.Parallel()
			item := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, row.body))
			checkRepairFields(t, item, row.kind, 1)
		})
	}
}

func TestGitHubRepairDeclarationsRequireVisibleWholeLines(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, kind string
		number           int64
	}{
		{"qualified revert", "Reverts eXample/SaMPle#2 \r\n", "revert", 2},
		{"repair URL", "Repairs https://github.com/Example/Sample/pull/3", "fix", 3},
		{"safe integer maximum", "Reverts #9007199254740991", "revert", 9007199254740991},
		{"case-sensitive verb", "reverts #1", "", 0},
		{"cross repository", "Reverts example/another#1\nFixes https://github.com/other/sample/pull/2", "", 0},
		{"current pull request", "Reverts #20\nFixes https://github.com/example/sample/pull/20", "", 0},
		{"unsafe integer", "Reverts #9007199254740992", "", 0},
		{"zero", "Reverts #0", "", 0},
		{"not a whole target", "Reverts #1.\nFixes https://github.com/example/sample/pull/2?x=1", "", 0},
		{"competing declarations", "Reverts #1\n\nFixes https://github.com/example/sample/pull/2", "", 0},
		{"repeated declaration", "Reverts #1\nReverts #1", "", 0},
		{"fences", "```md\nReverts #1\n```\n\n~~~\nFixes https://github.com/example/sample/pull/2\n~~~", "", 0},
		{"next after code", "    Reverts #1\n\nReverts #2", "revert", 2},
		{"inline code", "An example `prefix\nReverts #1\nsuffix`.", "", 0},
		{"HTML comment", "<!--\nReverts #1\n-->", "", 0},
		{"unclosed inline comment", "Reverts #1\nNote <!--\nReverts #2", "", 0},
		{"next after HTML comment", "<!--\nReverts #1\n-->\nReverts #2", "revert", 2},
		{"ambiguous HTML comment syntax", "Note <!-- a -- b\nReverts #1\n-->\n\nReverts #2", "", 0},
		{"HTML attribute", "<span title=\"\nReverts #1\n\">Text</span>", "", 0},
		{"HTML container across blank lines", "<details>\n\nReverts #1\n\n</details>", "", 0},
		{"unclosed details", "<details>\n\nReverts #1", "", 0},
		{"next after closed details", "<details><summary>Example</summary>\nReverts #1\n</details>\n\nFixes https://github.com/example/sample/pull/2", "fix", 2},
		{"quote", "> Quote\nReverts #1", "", 0},
		{"indented list text", "- Example\n  Reverts #1", "", 0},
		{"link label", "[example\nReverts #1\n](https://example.invalid)", "", 0},
		{"link title", "[example](https://example.invalid \"\nReverts #1\n\")", "", 0},
		{"image alt", "![example\nReverts #1\n](https://example.invalid)", "", 0},
		{"next after link", "[example](https://example.invalid \"\nReverts #1\n\")\nReverts #2", "revert", 2},
		{"GitHub alert", "> [!NOTE]\nReverts #1", "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, row.body))
			checkRepairFields(t, item, row.kind, row.number)
		})
	}
}

func TestGitHubRepairDeclarationsRequireAuthenticMergeMetadata(t *testing.T) {
	t.Parallel()
	raw := repairDeliveryWithBody(t, "Reverts #1")
	t.Run("wrong signature", func(t *testing.T) {
		t.Parallel()
		publisher := &bodyPublisher{}
		status := publishRepairDelivery(t, "different-fixture-secret", "pull_request", raw, publisher, WithBodies(true))
		if status != http.StatusUnauthorized || len(publisher.published) != 0 {
			t.Fatalf("HTTP %d, published %d envelopes, want 401 and none", status, len(publisher.published))
		}
	})
	for _, row := range []struct{ name, before, after string }{
		{"opened", `"action":"closed"`, `"action":"opened"`},
		{"unmerged", `"merged":true`, `"merged":false`},
		{"string merged", `"merged":true`, `"merged":"true"`},
		{"duplicate merged", `"merged":true`, `"merged":false,"merged":true`},
		{"other base repository", `"EXAMPLE/Sample"`, `"example/other"`},
		{"missing top repository", `"full_name":"example/sample"`, `"name":"sample","owner":{"login":"example"}`},
		{"missing current number", `"number":20`, `"number":null`},
		{"different current number", `"number":20`, `"number":21`},
		{"fractional current number", `"number":20`, `"number":20.000000000000000001`},
		{"short commit", `"0123456789abcdef0123456789abcdef01234567"`, `"0123456789"`},
		{"zero commit", `"0123456789abcdef0123456789abcdef01234567"`, `"0000000000000000000000000000000000000000"`},
		{"invalid merge time", `"2020-01-02T03:04:05Z"`, `"yesterday"`},
		{"missing merge time", `"2020-01-02T03:04:05Z"`, `null`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			variant := []byte(strings.Replace(string(raw), row.before, row.after, 1))
			if string(variant) == string(raw) {
				t.Fatal("test mutation did not change the signed delivery")
			}
			item := receivedRepairEnvelope(t, "pull_request", variant)
			checkRepairFields(t, item, "", 0)
		})
	}
	item := receivedRepairEnvelope(t, "pull_request_review", raw)
	checkRepairFields(t, item, "", 0)
}

func TestGitHubRepairDeclarationsReadTheCompleteBody(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("𝔸", 2048)
	repairBody := prefix + "\n\nReverts #1"
	item := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, repairBody))
	checkRepairFields(t, item, "revert", 1)
	control := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, prefix+"\n\nNo declaration"))
	checkRepairFields(t, control, "", 0)
	if item.Payload != control.Payload || !strings.Contains(item.Payload, `"body_truncated":"true"`) {
		t.Fatalf("different suffixes after the cap changed normalized payload, or body_truncated is absent")
	}
	projected, err := githubbody.Of(item)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := githubbody.PullRequestOf(projected)
	if err != nil || decoded.PullRequest.Body != repairBody {
		t.Fatalf("legacy decoder returned a different pull request body or an error: %v", err)
	}
	first := "Reverts #1\n\n" + prefix
	beforeCap := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, first))
	checkRepairFields(t, beforeCap, "revert", 1)
	afterCap := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, first+"\n\nReverts #2"))
	checkRepairFields(t, afterCap, "", 0)
	if afterCap.Payload != beforeCap.Payload {
		t.Error("second declaration past the cap changed the normalized payload")
	}
	oversize := "Reverts #1\n\n" + strings.Repeat("𝔸", (256<<10)/4)
	tooLong := receivedRepairEnvelope(t, "pull_request", repairDeliveryWithBody(t, oversize))
	checkRepairFields(t, tooLong, "", 0)
	if tooLong.GithubBody == "" || tooLong.GithubBodyOmitted != nil {
		t.Error("oversize Markdown affected legacy body projection")
	}
}

type repairRefusingPublisher struct {
	bodyPublisher
	repairRefused int
}

func (p *repairRefusingPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	if item.RepairDeclarationVersion != nil {
		p.repairRefused++
		return bus.ErrTooLarge
	}
	return p.bodyPublisher.PublishEachWithin(ctx, item, published)
}

func TestGitHubRepairDeclarationsPreserveLegacyBodyAndOmission(t *testing.T) {
	t.Parallel()
	const wantBody = `{"action":"closed","number":20,"repository":{"full_name":"example/sample"},"pull_request":{"number":20,"state":"closed","merged":true,"merged_at":"2020-01-02T03:04:05Z","merge_commit_sha":"0123456789abcdef0123456789abcdef01234567","merged_by":{"login":"example-user"},"base":{"repo":{"full_name":"EXAMPLE/Sample"}},"body":"Reverts #1"}}`
	raw := []byte(strings.Replace(wantBody, `"body":"Reverts #1"`, `"unused":{"value":42},"body":"Reverts #1"`, 1))
	item := receivedRepairEnvelope(t, "pull_request", raw)
	if item.GithubBody != wantBody || item.Topic != "notifications.github.example.sample.pr.20" || item.GithubBodyOmitted != nil {
		t.Fatalf("projected body = %q, subject = %q, marker = %v", item.GithubBody, item.Topic, item.GithubBodyOmitted)
	}
	wire := checkRepairFields(t, item, "revert", 1)
	decoded, err := listenerwire.DecodeEnvelope(wire)
	if err != nil || decoded.RepairDeclarationVersion == nil || *decoded.RepairDeclarationVersion != 1 || decoded.RepairDeclarationKind != "revert" || decoded.RepairDeclarationPrNumber == nil || *decoded.RepairDeclarationPrNumber != 1 {
		t.Fatalf("Go decoder did not retain the version 1 revert of #1: %v", err)
	}
	malformed := strings.Replace(string(wire), `"repair_declaration_pr_number":1`, `"repair_declaration_pr_number":1.5`, 1)
	if _, err := listenerwire.DecodeEnvelope([]byte(malformed)); err == nil {
		t.Error("Go decoder accepted a fractional pull request number")
	}

	legacy := item
	legacy.RepairDeclarationVersion, legacy.RepairDeclarationKind, legacy.RepairDeclarationPrNumber = nil, "", nil
	legacyLimit := marshalledSize(t, legacy) + contracts.GithubBodyHeadroom
	publisher := &repairRefusingPublisher{bodyPublisher: bodyPublisher{maxPayload: legacyLimit}}
	status := publishRepairDelivery(t, "s", "pull_request", raw, publisher, WithBodies(true))
	if status != http.StatusOK || len(publisher.published) != 1 || publisher.repairRefused != 0 || publisher.published[0].GithubBody != wantBody || publisher.published[0].GithubBodyOmitted != nil {
		t.Fatalf("at the body boundary HTTP %d, %d published, %d refused, want the original body without a publish failure", status, len(publisher.published), publisher.repairRefused)
	}
	checkRepairFields(t, publisher.published[0], "", 0)

	for _, row := range []struct {
		name                         string
		bodies, tooLarge             bool
		maxPayload                   int64
		wantBody                     string
		wantMarker                   bool
		wantRefused, wantBodyRefused int
	}{
		{"bodies disabled", false, false, 0, "", false, 0, 0},
		{"legacy body within headroom", true, false, legacyLimit - 1, "", true, 0, 0},
		{"unknown limit refuses the added fields", true, false, 0, wantBody, false, 1, 0},
		{"unknown limit refuses even the legacy body", true, true, 0, "", true, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &repairRefusingPublisher{
				bodyPublisher: bodyPublisher{maxPayload: row.maxPayload, tooLarge: row.tooLarge},
			}
			status := publishRepairDelivery(t, "s", "pull_request", raw, publisher, WithBodies(row.bodies))
			if status != http.StatusOK || len(publisher.published) != 1 || publisher.repairRefused != row.wantRefused || publisher.refused != row.wantBodyRefused {
				t.Fatalf("HTTP %d, %d published, %d repair refusals, %d body refusals", status, len(publisher.published), publisher.repairRefused, publisher.refused)
			}
			got := publisher.published[0]
			checkRepairFields(t, got, "", 0)
			if got.Payload != legacy.Payload || got.Topic != legacy.Topic || got.GithubBody != row.wantBody || (got.GithubBodyOmitted != nil) != row.wantMarker {
				t.Fatalf("legacy payload, topic or body changed: topic %q, body %q, marker %v", got.Topic, got.GithubBody, got.GithubBodyOmitted)
			}
			if row.wantMarker {
				body, err := githubbody.Of(got)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := githubbody.PullRequestOf(body); !errors.Is(err, githubbody.ErrOmitted) {
					t.Fatalf("legacy decoder returned %v for omitted body, want ErrOmitted", err)
				}
			} else if !row.bodies {
				if _, err := githubbody.Of(got); !errors.Is(err, githubbody.ErrNone) {
					t.Fatalf("legacy decoder returned %v with bodies disabled, want ErrNone", err)
				}
			}
		})
	}
}
