package text

import (
	"testing"
)

var twoOrigins = NewOrigins("https://a.example.test", "https://b.example.test")

func TestAURLOfAnotherHostIsNoReference(t *testing.T) {
	for _, page := range []string{"https://other.example.test/issues/ABC-1", "http://b.example.test/issues/ABC-1", "https://b.example.test.other.example.test/issues/ABC-1"} {
		got := Refs(ExtractAt(page, twoOrigins))
		if len(got) != 1 || got[0].Kind != "url" || got[0].ID != page {
			t.Errorf("ExtractAt(%q) = %+v, want the URL it is", page, got)
		}
		if ref, ok := ParseRef(page, twoOrigins); ok {
			t.Errorf("ParseRef(%q) = %+v, want no reference", page, ref)
		}
	}
}

func TestNoOriginsReadsOnlyDispatchReferences(t *testing.T) {
	got := Refs(ExtractAt("dispatch://ABC-1 https://a.example.test/issues/ABC-1", Origins{}))
	if len(got) != 2 || got[0].Kind != "issue" || got[0].IssueKey != "ABC-1" || got[1].Kind != "url" {
		t.Fatalf("ExtractAt with no origins = %+v, want the issue, then the dashboard URL as a URL", got)
	}
}

func TestNewOriginsSkipsWhatNamesNoOrigin(t *testing.T) {
	if hosts := NewOrigins("", "not a url").Hosts(); len(hosts) != 0 {
		t.Fatalf("NewOrigins of an empty value and one with no scheme or host names the hosts %q, want none", hosts)
	}
	origins := NewOrigins("https://a.example.test", "", "not a url", "https://b.example.test")
	if got := Refs(ExtractAt("https://b.example.test/issues/ABC-1", origins)); len(got) != 1 || got[0].Kind != "issue" {
		t.Fatalf("ExtractAt of the second origin = %+v, want the issue", got)
	}
	if got := Refs(ExtractAt("https://a.example.test/issues/ABC-1", NewOrigins("https://a.example.test"))); len(got) != 1 || got[0].Kind != "issue" {
		t.Fatalf("ExtractAt with the canonical origin alone = %+v, want the issue", got)
	}
}

func TestEachOriginKeepsItsOwnBasePath(t *testing.T) {
	origins := NewOrigins("https://a.example.test/dispatch/", "https://b.example.test")
	for page, want := range map[string]string{
		"https://a.example.test/dispatch/issues/ABC-1": "issue",
		"https://a.example.test/issues/ABC-1":          "url",
		"https://b.example.test/issues/ABC-1":          "issue",
		"https://b.example.test/dispatch/issues/ABC-1": "url",
	} {
		if got := Refs(ExtractAt(page, origins)); len(got) != 1 || got[0].Kind != want {
			t.Errorf("ExtractAt(%q) = %+v, want kind %s", page, got, want)
		}
	}
}

func TestALinkAtAServedOrFormerAddressIsAReferenceInAnyCase(t *testing.T) {
	origins := ServerOrigins("https://a.example.test", []string{"https://b.example.test"}, []string{"http://old.example.test:8080"})
	for _, row := range []struct {
		name, page string
		reference  bool
	}{
		{"the canonical origin", "https://a.example.test/issues/ABC-1", true},
		{"a served address", "https://b.example.test/issues/ABC-1", true},
		{"a former address", "http://old.example.test:8080/issues/ABC-1", true},
		{"the canonical origin's host in upper case", "https://A.EXAMPLE.TEST/issues/ABC-1", true},
		{"a served address's host in mixed case", "https://B.Example.Test/issues/ABC-1", true},
		{"a former address's host in mixed case", "http://Old.EXAMPLE.test:8080/issues/ABC-1", true},
		{"a served address with its scheme's default port written out", "https://b.example.test:443/issues/ABC-1", true},
		{"the canonical origin with its default port in upper case", "https://A.EXAMPLE.TEST:443/issues/ABC-1", true},
		{"a served address's host at another port", "https://b.example.test:8443/issues/ABC-1", false},
		{"another host", "https://other.example.test/issues/ABC-1", false},
		{"another host in upper case", "https://OTHER.EXAMPLE.TEST/issues/ABC-1", false},
		{"a served address's host under another scheme", "http://b.example.test/issues/ABC-1", false},
		{"a former address's host under another scheme", "https://old.example.test:8080/issues/ABC-1", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := Refs(ExtractAt("see "+row.page+" now", origins))
			ref, ok := ParseRef(row.page, origins)
			if row.reference {
				if len(got) != 1 || got[0].Kind != "issue" || got[0].IssueKey != "ABC-1" {
					t.Errorf("ExtractAt(%q) = %+v, want the issue ABC-1", row.page, got)
				}
				if !ok || ref.Kind != "issue" || ref.IssueKey != "ABC-1" {
					t.Errorf("ParseRef(%q) = %+v, %t; want the issue ABC-1", row.page, ref, ok)
				}
				return
			}
			if len(got) != 1 || got[0].Kind != "url" || got[0].ID != row.page {
				t.Errorf("ExtractAt(%q) = %+v, want the URL it is", row.page, got)
			}
			if ok {
				t.Errorf("ParseRef(%q) = %+v, want no reference", row.page, ref)
			}
		})
	}
}
