package docref

import (
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatchref"
)

const (
	tables        = "../../dispatch/text/testdata/"
	tableServer   = "https://dispatch.test"
	trimmedTokens = ".,:;!?*_~)"
)

type tableCase struct {
	value  string
	origin string
	source string
}

func TestParseReadsEachSharedTableDocumentAsTheServerDoes(t *testing.T) {
	cases := sharedTableCases(t)
	same, refused := 0, 0
	for _, c := range cases {
		shared, version, read := serverReads(c)
		got, err := Parse(c.value)
		switch {
		case read && shared.Kind == "artifact":
			same++
			checkSameDocument(t, c, shared, version, got, err)
		case err == nil && isDocument(got) && namesSlug(c.value):
			refused++
			t.Errorf("%s: Parse(%q) = %+v, and the server reads no document there", c.source, c.value, got)
		case !read && namesSlug(c.value):
			refused++
		}
	}
	if same == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: %d table cases, %d the server reads as a document, %d it refuses as one", len(cases), same, refused)
	}
}

func checkSameDocument(t *testing.T, c tableCase, shared dispatchref.Ref, version string, got Ref, err error) {
	t.Helper()
	if version != "" && !dispatchref.IsVersion(version) {
		if err == nil {
			t.Errorf("%s: Parse(%q) = %+v, and the server's version %q is no version", c.source, c.value, got, version)
		}
		return
	}
	if err != nil || !isDocument(got) {
		t.Errorf("%s: Parse(%q) = %+v, %v; the server reads the document %+v, version %q", c.source, c.value, got, err, shared, version)
		return
	}
	slug := got.Slug
	if slug == "" {
		slug = got.ID
	}
	if got.Kind == Spec {
		slug = "spec"
	}
	gotVersion := ""
	if got.Version != nil {
		gotVersion = strconv.Itoa(*got.Version)
	}
	if got.Issue != shared.IssueKey || got.Project != shared.Project || got.Session != shared.Session || slug != shared.ID || gotVersion != version {
		t.Errorf("%s: Parse(%q) = %+v; the server reads the document %+v, version %q", c.source, c.value, got, shared, version)
	}
}

func serverReads(c tableCase) (dispatchref.Ref, string, bool) {
	if rest, ok := strings.CutPrefix(c.value, "dispatch://"); ok {
		return dispatchref.ParseAddress(rest)
	}
	return dispatchref.ParsePage(c.value, dispatchref.NewOrigins(c.origin))
}

func isDocument(ref Ref) bool {
	return ref.Kind == Artifact || ref.Kind == AgentFile || ref.Kind == Spec
}

func namesSlug(value string) bool {
	rest, ok := strings.CutPrefix(value, "dispatch://")
	if !ok {
		return true
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 || parts[len(parts)-2] != "artifact" {
		return false
	}
	name, _, _ := strings.Cut(parts[len(parts)-1], "@")
	return dispatchref.IsArtifactSlug(name)
}

func sharedTableCases(t *testing.T) []tableCase {
	t.Helper()
	var texts []struct {
		Body   string   `json:"body"`
		Origin string   `json:"origin"`
		Refs   []string `json:"refs"`
		InCode []string `json:"inCode"`
	}
	readTable(t, "dispatch-text-references.json", &texts)
	var hrefs []struct {
		Href string `json:"href"`
		Ref  string `json:"ref"`
	}
	readTable(t, "dispatch-href-references.json", &hrefs)
	var cases []tableCase
	for _, row := range texts {
		origin := row.Origin
		if origin == "" {
			origin = tableServer
		}
		for _, value := range slices.Concat(row.Refs, row.InCode) {
			cases = append(cases, tableCase{value, origin, "text table reference"})
		}
		for _, value := range bodyTokens(row.Body, origin) {
			cases = append(cases, tableCase{value, origin, "text table body " + strconv.Quote(row.Body)})
		}
	}
	for _, row := range hrefs {
		cases = append(cases,
			tableCase{row.Ref, tableServer, "href table reference"},
			tableCase{tableServer + row.Href, tableServer, "href table page"})
	}
	if len(texts) == 0 || len(hrefs) == 0 {
		t.Fatalf("UNKNOWN: the text table holds %d rows and the href table %d", len(texts), len(hrefs))
	}
	return cases
}

func bodyTokens(body, origin string) []string {
	var tokens []string
	for _, start := range []string{"dispatch://", "http://", "https://"} {
		rest := body
		for {
			at := strings.Index(rest, start)
			if at < 0 {
				break
			}
			token := rest[at:]
			if end := strings.IndexFunc(token, endsToken); end >= 0 {
				token = token[:end]
			}
			rest = rest[at+len(start):]
			if start != "dispatch://" && !sameOrigin(token, origin) {
				continue
			}
			tokens = append(tokens, token)
			if trimmed := strings.TrimRight(token, trimmedTokens); trimmed != token {
				tokens = append(tokens, trimmed)
			}
		}
	}
	return tokens
}

func endsToken(r rune) bool {
	return unicode.IsSpace(r) || unicode.Is(unicode.Z, r) || strings.ContainsRune("<>[]\"'`|", r)
}

func sameOrigin(token, origin string) bool {
	page, err := url.Parse(token)
	if err != nil {
		return false
	}
	server, err := url.Parse(origin)
	return err == nil && strings.EqualFold(page.Scheme, server.Scheme) && strings.EqualFold(page.Host, server.Host)
}

func readTable(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(tables + name)
	if err != nil {
		t.Fatalf("UNKNOWN: read %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("UNKNOWN: decode %s: %v", name, err)
	}
}
