package dispatch

import (
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
)

func TestW11DaemonNegotiatedIssue(t *testing.T) {
	base, err := url.Parse(os.Getenv("W11_DISPATCH_URL"))
	if err != nil || base.Scheme != "http" || base.Hostname() != "127.0.0.1" {
		t.Fatalf("expected the disposable Dispatch server on loopback: %v", err)
	}
	wantMarker, err := strconv.ParseBool(os.Getenv("W11_MARKED"))
	if err != nil {
		t.Fatal(err)
	}
	key := os.Getenv("W11_ISSUE_KEY")
	primary, verification := os.Getenv("W11_PRIMARY_ID"), os.Getenv("W11_VERIFICATION_ID")
	if key == "" || primary == "" || verification == "" || primary == verification {
		t.Fatal("the fixture did not pass distinct issue and document identities")
	}
	client := New(base.String(), 427, http.DefaultTransport)
	issue, err := client.IssueRow(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Key != key || issue.PrimaryArtifactID != primary || issue.VerificationArtifactID != verification || issue.RequirementsAsNodes != wantMarker {
		t.Fatalf("negotiated issue %q has the wrong marker or document identities: %+v", key, issue)
	}
	family, err := client.IssueChildren(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if family.Children == nil || family.PrimaryArtifactID != primary || family.RequirementsAsNodes != wantMarker {
		t.Fatalf("negotiated issue family for %q has the wrong marker or children: %+v", key, family)
	}
}
