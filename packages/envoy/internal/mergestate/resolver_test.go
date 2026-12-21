package mergestate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/lonecr"
)

type mergeCatalog struct {
	repositories      []string
	err               error
	installationsRead []int64
	installationLists int
}

func (c *mergeCatalog) ReadInstallations(context.Context) ([]Installation, error) {
	c.installationLists++
	return []Installation{{ID: 7, AccountLogin: "acme"}, {ID: 8, AccountLogin: "not-acme"}}, c.err
}

func (c *mergeCatalog) ReadInstallationRepositoriesByID(_ context.Context, id int64) ([]string, error) {
	c.installationsRead = append(c.installationsRead, id)
	return c.repositories, c.err
}

func TestMergeStateResolvesSanitizedTopicFromCanonicalCatalog(t *testing.T) {
	for _, test := range []struct {
		name         string
		repositories []string
		want         []string
		wantError    bool
	}{
		{"dot", []string{"acme/site.io"}, []string{"site.io"}, false},
		{"underscore", []string{"acme/site_io"}, []string{"site_io"}, false},
		{"collision", []string{"acme/site.io", "acme/site_io", "acme/site.io"}, []string{"site.io", "site_io"}, false},
		{"absent", []string{"acme/other"}, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := &mergeCatalog{repositories: test.repositories}
			matches, err := resolveRepository(context.Background(), catalog, PullRequest{Owner: "acme", Repo: "site_io", Number: "1"})
			if (err != nil) != test.wantError {
				t.Fatalf("resolve: %v, want error %t", err, test.wantError)
			}
			var got []string
			for _, p := range matches {
				if p.Owner != "acme" || p.Number != "1" || p.TopicOnly {
					t.Fatalf("invalid canonical target: %+v", p)
				}
				got = append(got, p.Repo)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("lookup repositories %v, want every canonical match %v", got, test.want)
			}
			if !slices.Equal(catalog.installationsRead, []int64{7}) {
				t.Fatalf("read unrelated installations: %v", catalog.installationsRead)
			}
		})
	}
	catalog := &mergeCatalog{err: errors.New("catalog unavailable")}
	if _, err := resolveRepository(context.Background(), catalog, PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}); err == nil {
		t.Fatal("catalog failure guessed a repository")
	}
}

func TestMergeStateConfiguredCurrentCaseRetainsCatalogSpelling(t *testing.T) {
	catalog := &mergeCatalog{repositories: []string{"acme/Site.IO"}}
	got, err := resolveRepository(t.Context(), catalog, PullRequest{Owner: "AcMe", Repo: "SiTe_iO", Number: "1"})
	want := []PullRequest{{Owner: "acme", Repo: "Site.IO", Number: "1"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("configured current name did not retain the authoritative spelling: got=%+v err=%v want=%+v", got, err, want)
	}
}

func TestMergeStateDiscoverySharesOneFreshCatalogWithinEachPass(t *testing.T) {
	catalog := &mergeCatalog{repositories: []string{"acme/site_io", "acme/site.io"}}
	resolve := NewRepositoryResolver(catalog)
	for _, number := range []string{"1", "2"} {
		matches, err := resolve(context.Background(), PullRequest{Owner: "acme", Repo: "site_io", Number: number})
		if err != nil || len(matches) != 2 {
			t.Fatalf("fresh discovery targets=%v error=%v", matches, err)
		}
	}
	if catalog.installationLists != 1 || !slices.Equal(catalog.installationsRead, []int64{7}) {
		t.Fatalf("one pass repeated its fresh catalog: installation lists=%d repository lists=%v", catalog.installationLists, catalog.installationsRead)
	}
	catalog.repositories = []string{"acme/site_io"}
	withinPass, err := resolve(context.Background(), PullRequest{Owner: "acme", Repo: "site_io", Number: "3"})
	if err != nil || len(withinPass) != 2 {
		t.Fatalf("catalog changed within a pass: targets=%v error=%v", withinPass, err)
	}
	nextPass, err := NewRepositoryResolver(catalog)(context.Background(), PullRequest{Owner: "acme", Repo: "site_io", Number: "4"})
	if err != nil || len(nextPass) != 1 || catalog.installationLists != 2 || !slices.Equal(catalog.installationsRead, []int64{7, 7}) {
		t.Fatalf("new pass reused the old snapshot: targets=%v error=%v installation lists=%d repository lists=%v", nextPass, err, catalog.installationLists, catalog.installationsRead)
	}
}

// A topic record's owner and repository come from a session's stored interest topic, so either
// can hold a lone carriage return. The resolution failure's error and Dispatch's line for it show
// such a token as lonecr.LoneCRWords and keep every other byte, and the record keeps its tokens.
func TestMergeStateResolutionFailureShowsALoneCRTokenAsWords(t *testing.T) {
	const words = lonecr.LoneCRWords
	for _, tc := range []struct {
		name, owner, repo, shown string
	}{
		{"owner-lone-cr", "own\rer", "site", words + "/site"},
		{"repo-lone-cr", "acme", "si\rte", "acme/" + words},
		{"both-lone-cr", "own\rer", "si\rte", words + "/" + words},
		{"owner-mixed", "own\rer\r\nx", "site", words + "/site"},
		{"owner-trailing-cr", "owner\r", "site", words + "/site"},
		{"owner-lf", "own\ner", "site", "own\ner/site"},
		{"owner-crlf", "own\r\ner", "site", "own\r\ner/site"},
		{"owner-literal", `own\rer`, "site", `own\rer/site`},
		{"ordinary", "acme", "site", "acme/site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantError := "merge-state topic " + tc.shown + " resolves to no installed repository"
			topic := PullRequest{Owner: tc.owner, Repo: tc.repo, Number: "1", TopicOnly: true}
			if _, err := resolveRepository(t.Context(), &mergeCatalog{}, topic); err == nil || err.Error() != wantError {
				t.Fatalf("resolution error %q, want %q", err, wantError)
			}

			now := time.Unix(100, 0)
			bucket := newMemBucket()
			if _, _, err := update(bucket, topic, true, func(rec *Record) error {
				rec.Owe("")
				rec.InterestUntil = now.Add(3 * ScanInterval).UnixMilli()
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Now: func() time.Time { return now },
				Log:         slog.New(slog.NewJSONHandler(&logged, nil)),
				NewResolver: func() RepositoryResolver { return NewRepositoryResolver(&mergeCatalog{}) }}
			reader.Pass(t.Context())

			var line struct {
				Msg   string `json:"msg"`
				Repo  string `json:"repo"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(logged.Bytes(), &line); err != nil {
				t.Fatalf("read the pass's one log line %q: %v", logged.String(), err)
			}
			if line.Msg != "merge state repository resolution failed" || line.Repo != tc.shown || line.Error != wantError {
				t.Fatalf("logged msg=%q repo=%q error=%q, want repo %q and error %q", line.Msg, line.Repo, line.Error, tc.shown, wantError)
			}
			if rec, ok := readRecord(t, bucket, topic); !ok || rec.Owner != tc.owner || rec.Repo != tc.repo {
				t.Fatalf("stored topic record %q/%q (found %t), want its tokens %q/%q kept", rec.Owner, rec.Repo, ok, tc.owner, tc.repo)
			}
		})
	}
}
