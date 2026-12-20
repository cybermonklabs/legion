package webhook

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func postGitHubWithHook(t *testing.T, rig *seriesRig, event, hook string) {
	t.Helper()
	postGitHubBody(t, rig, event, hook, pingBody)
}

func postGitHubBody(t *testing.T, rig *seriesRig, event, hook, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", "d-bound")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Hook-ID", hook)
	req.Header.Set("X-Hub-Signature-256", githubSign("secret", []byte(body)))
	rr := httptest.NewRecorder()
	rig.github.ServeHTTP(rr, req)
	if rr.Code >= 500 {
		t.Fatalf("event %q hook %q answered %d", event, hook, rr.Code)
	}
}

// countUnder is the sum of every sample of body whose series begins with prefix.
func countUnder(body, prefix string) int {
	var total int
	for line := range strings.Lines(body) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			_, value, _ := strings.Cut(strings.TrimSpace(rest), " ")
			total += atoi(value)
		}
	}
	return total
}

func deliveriesUnder(body, route, event, hook string) int {
	return countUnder(body, fmt.Sprintf("envoy_webhook_deliveries_total{route=%q,event=%q,hook=%q,", route, event, hook))
}

func deliveriesWith(body, route, event, hook, action string) int {
	return countUnder(body, fmt.Sprintf("envoy_webhook_deliveries_total{route=%q,event=%q,hook=%q,action=%q,", route, event, hook, action))
}

func TestWebhookDeliveryLabelFormsAndCombinationLimit(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the process logger.
	longest, widest := strings.Repeat("e", 64), strings.Repeat("9", 20)
	for _, scenario := range []string{"forms", "combinations"} {
		t.Run(scenario, func(t *testing.T) {
			var logs logtest.Recorder
			logtest.SetDefault(t, &logs)
			rig := newSeriesRig()
			type tuple struct{ event, hook string }
			admitted := map[tuple]int{}
			// The overflow combination's deliveries with no action and with one.
			overflowNone, overflowOther := 0, 0
			if scenario == "forms" {
				for _, delivery := range []struct{ event, hook, body, wantEvent, wantHook, wantAction string }{
					{strings.Repeat("e", 65), testHook, pingBody, "other", testHook, "none"},
					{"New_Event", testHook, pingBody, "other", testHook, "none"},
					{"Issues", testHook, issuesOpened, "other", testHook, "other"},
					{"ping", "not-digits", pingBody, "ping", "other", "none"},
					{"ping", strings.Repeat("9", 21), pingBody, "ping", "other", "none"},
					{"issues", "not-digits", issuesOpened, "issues", "other", "opened"},
					{"new_provider_event_7", "none", pingBody, "new_provider_event_7", "none", "none"},
					{"sub_issues", "", pingBody, "sub_issues", "", "none"},
					{longest, widest, pingBody, longest, widest, "none"},
					{"other", "other", pingBody, "other", "other", "none"},
					{"Bad_Event", "not-digits", issuesOpened, "other", "other", "other"},
				} {
					before := deliveriesWith(rig.scrape(), "github", delivery.wantEvent, delivery.wantHook, delivery.wantAction)
					postGitHubBody(t, rig, delivery.event, delivery.hook, delivery.body)
					body := rig.scrape()
					if got := deliveriesWith(body, "github", delivery.wantEvent, delivery.wantHook, delivery.wantAction); got != before+1 {
						t.Errorf("event %q hook %q counted %d, want %d under (%q,%q,%q)", delivery.event, delivery.hook, got, before+1, delivery.wantEvent, delivery.wantHook, delivery.wantAction)
					}
					if delivery.event != delivery.wantEvent || delivery.hook != delivery.wantHook {
						if got := deliveriesUnder(body, "github", delivery.event, delivery.hook); got != 0 {
							t.Errorf("invalid tuple (%q,%q) retained its labels: %d", delivery.event, delivery.hook, got)
						}
					}
				}
				admitted = map[tuple]int{
					{"other", testHook}: 3, {"ping", "other"}: 2, {"issues", "other"}: 1,
					{"new_provider_event_7", "none"}: 1, {"sub_issues", ""}: 1, {longest, widest}: 1,
				}
				overflowNone, overflowOther = 1, 1
			}
			// Slack's two combinations hold 2 of the 64 slots from the start.
			remaining := 62 - len(admitted)
			for i := range remaining {
				hook := fmt.Sprint(i)
				postGitHubWithHook(t, rig, "ping", hook)
				admitted[tuple{"ping", hook}] = 1
			}
			first := fmt.Sprint(remaining)
			postGitHubWithHook(t, rig, "ping", first)
			postGitHubBody(t, rig, "issues", "999", issuesOpened)
			postGitHubWithHook(t, rig, "ping", first)
			overflowNone, overflowOther = overflowNone+2, overflowOther+1
			postGitHubWithHook(t, rig, "ping", "0")
			admitted[tuple{"ping", "0"}]++
			for _, body := range []string{slackChallenge, slackMention} {
				if code := rig.postSlack(t, body, true); code != http.StatusOK {
					t.Fatalf("Slack answered %d", code)
				}
			}
			body := rig.scrape()
			for combination, want := range admitted {
				if got := deliveriesUnder(body, "github", combination.event, combination.hook); got != want {
					t.Errorf("admitted tuple (%q,%q) counted %d, want %d", combination.event, combination.hook, got, want)
				}
			}
			for action, want := range map[string]int{"none": overflowNone, "other": overflowOther} {
				if got := deliveriesWith(body, "github", "other", "other", action); got != want {
					t.Errorf("GitHub overflow counted %d under the action %s, want %d", got, action, want)
				}
			}
			if got := deliveriesUnder(body, "github", "other", "other"); got != overflowNone+overflowOther {
				t.Errorf("GitHub overflow counted %d, want %d", got, overflowNone+overflowOther)
			}
			for _, refused := range []tuple{{"ping", first}, {"issues", "999"}} {
				if got := deliveriesUnder(body, "github", refused.event, refused.hook); got != 0 {
					t.Errorf("tuple (%q,%q) past the cap kept its labels: %d", refused.event, refused.hook, got)
				}
			}
			for _, event := range []string{"message", "mention"} {
				if got := deliveriesUnder(body, "slack", event, "none"); got != 1 {
					t.Errorf("Slack %s counted %d, want 1 after GitHub filled the table", event, got)
				}
			}
			if strings.Contains(body, `route="other"`) || strings.Contains(body, `route="slack",event="other"`) {
				t.Error("overflow collapsed a handler route or a reserved Slack tuple")
			}
			var warned int
			for _, record := range logs.Records() {
				if record.Message != "envoy metric label values counted as other" {
					continue
				}
				warned++
				fields := map[string]string{}
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Value.Kind() == slog.KindGroup {
						for _, label := range attr.Value.Group() {
							fields[attr.Key+"."+label.Key] = label.Value.String()
						}
					} else {
						fields[attr.Key] = attr.Value.String()
					}
					return true
				})
				wantCause, wantEvent, wantHook := "limit", "ping", first
				if scenario == "forms" {
					wantCause, wantEvent, wantHook = "form", longest, testHook
				}
				if record.Level != slog.LevelWarn || fields["metric"] != deliveriesMetric || fields["cause"] != wantCause || fields["refused.route"] != "github" || fields["refused.event"] != wantEvent || fields["refused.hook"] != wantHook {
					t.Errorf("warning level %s fields %v; want cause=%s event=%q hook=%q", record.Level, fields, wantCause, wantEvent, wantHook)
				}
			}
			if warned != 1 {
				t.Errorf("warnings = %d, want exactly 1 for the table", warned)
			}
		})
	}
}
