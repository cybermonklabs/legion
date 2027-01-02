package corecmd

import (
	"encoding/json"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestRelatedReadsTitleAndTextFiles(t *testing.T) {
	x := &cmdtest.Exec{
		Files:   map[string][]byte{"title": []byte("Retry failed deliveries"), "-": []byte("The listener lost a reply.\n")},
		Replies: map[string][]cmdtest.Reply{"search-related": {{Body: []byte(`{"outcome":"none","search":"keyword","related":[]}`)}}},
	}
	err := runReadLeaf(t, x, addRelated, "related", "--project", "DSP", "--title-file", "title", "--text-file", "-", "--exclude-issue", "DSP-2", "--keywords-only")
	if err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 1 || len(x.RawCalls) != 0 || len(x.Printed) != 1 {
		t.Fatalf("requests = %+v, output = %+v", x.Calls, x.Printed)
	}
	in := x.Calls[0].In
	if in.Path["key"] != "DSP" || !reflect.DeepEqual(in.Query, url.Values{"include": {"other_projects"}}) {
		t.Fatalf("address = %+v, want project DSP and include=other_projects", in)
	}
	body, err := json.Marshal(in.Body)
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]json.RawMessage
	for _, decoder := range []struct {
		body []byte
		dest *map[string]json.RawMessage
	}{
		{body, &got}, {[]byte(`{"title":"Retry failed deliveries","text":"The listener lost a reply.\n","exclude_issues":["DSP-2"],"keywords_only":true}`), &want},
	} {
		if err := json.Unmarshal(decoder.body, decoder.dest); err != nil {
			t.Fatal(err)
		}
	}
	delete(got, "exclude_issue")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("related body = %s, want both file inputs and both filters", body)
	}
}

func TestRelatedRefusesInlineStdinPaths(t *testing.T) {
	for _, flag := range []string{"title", "text"} {
		for _, path := range []string{"/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"} {
			x := &cmdtest.Exec{}
			err := runReadLeaf(t, x, addRelated, "related", "--project", "DSP", "--"+flag, path)
			requireUsageWithoutCall(t, x, err, "--"+flag+"-file -")
		}
	}
}

func addRelated(dispatchcli.Registrar) {}
