//go:build testhooks

package artifacts_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type longFilesRig struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	issue    string
}

func newLongFilesRig(t *testing.T) longFilesRig {
	t.Helper()
	return newLongFilesRigOn(t, testserver.TestServerOptions{})
}

func newLongFilesRigOn(t *testing.T, options testserver.TestServerOptions) longFilesRig {
	t.Helper()
	options.Files = filestest.NewMemory()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	return longFilesRig{handler: handler, database: database, served: served, issue: testserver.FileIssue(t, handler)}
}

func longText(first, behind string) string {
	const line = "a line of padding between the two\n"
	return first + "\n" + strings.Repeat(line, filetext.FirstPart/len(line)+1) + strings.Repeat(line, 1000) + behind + "\n" + strings.Repeat(line, 1000)
}

func (rig longFilesRig) upload(t *testing.T, name, text string) string {
	t.Helper()
	id, _ := testserver.UploadFileVersion(t, rig.handler, rig.issue, name, "text/plain", []byte(text))
	rig.writePieces(t)
	return id
}

func (rig longFilesRig) writePieces(t *testing.T) {
	t.Helper()
	for {
		switch wrote, err := rig.database.WriteFreshFilePieces(t.Context()); {
		case err != nil:
			t.Fatalf("write the pieces of the uploaded files: %v", err)
		case !wrote:
			return
		}
	}
}

func (rig longFilesRig) find(t *testing.T, who, q, filters string) search.LongFileSearchResults {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/long-file-search-results?q="+url.QueryEscape(q)+filters, nil, who)
	if response.Code != http.StatusOK {
		t.Fatalf("the long files of %q%s: status %d: %s", q, filters, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[search.LongFileSearchResults](t, response)
}

func (rig longFilesRig) uploadToProject(t *testing.T, name, text string) string {
	t.Helper()
	response := apitest.MultipartRequest(t, rig.handler, "/api/v2/projects/FILES/artifacts", map[string]string{"name": name}, name, "text/plain", []byte(text), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload the project's %s: status %d: %s", name, response.Code, response.Body.String())
	}
	rig.writePieces(t)
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact.ID
}

func longFileNames(results search.LongFileSearchResults) []string {
	names := []string{}
	for _, item := range results.Items {
		names = append(names, item.Artifact.Name)
	}
	return names
}

func (rig longFilesRig) requireNames(t *testing.T, q, filters string, want ...string) search.LongFileSearchResults {
	t.Helper()
	results := rig.find(t, "alice", q, filters)
	if names := longFileNames(results); !slices.Equal(names, append([]string{}, want...)) {
		t.Errorf("the long files of %q%s are %q, want %q", q, filters, names, want)
	}
	if results.State != search.LongFilesRead {
		t.Errorf("the long files of %q%s are in state %q, want %q", q, filters, results.State, search.LongFilesRead)
	}
	return results
}

// TestALongFileIsFoundByTheTextBehindItsFirstPart: a file stands in the list for a searched word that its
// first 64 KiB lack, also where they hold another one, with its name, its issue, a passage of that later
// text and its link. It does not stand there for words that its first 64 KiB hold already. The passage holds
// the word that they lack, also where a later one holds another searched word and this one only its start.
func TestALongFileIsFoundByTheTextBehindItsFirstPart(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	id := rig.upload(t, "worker.log", longText("the marmoset starts", "then the quokka stopped, and the marmoset too"))
	rig.upload(t, "short.log", "the quokka is in a short file\n")

	for _, q := range []string{"quokka", "quokkas", "marmoset quokka", "quokka wallaby"} {
		results := rig.requireNames(t, q, "", "worker.log")
		if results.Total != 1 || results.TotalCapped || results.Filling {
			t.Errorf("the long files of %q say total %d, capped %t, filling %t, want 1 and neither", q, results.Total, results.TotalCapped, results.Filling)
		}
		if len(results.Items) != 1 {
			continue
		}
		hit := results.Items[0]
		if hit.Kind != "document" || hit.ID != id || hit.Issue == nil || hit.Issue.Key != rig.issue || hit.Owner.Key != rig.issue {
			t.Errorf("the hit of %q is %+v, want the document %s of %s", q, hit, id, rig.issue)
		}
		if !strings.Contains(hit.Snippet, "<mark>quokka</mark> stopped") {
			t.Errorf("the snippet of %q is %q, want the later passage with quokka marked", q, hit.Snippet)
		}
		if want := "/issues/" + rig.issue + "/artifacts/" + hit.Artifact.Slug + "?q=" + url.QueryEscape(q); hit.Href != want {
			t.Errorf("the link of %q is %q, want %q", q, hit.Href, want)
		}
	}
	rig.requireNames(t, "marmoset", "")
	rig.requireNames(t, "wallaby", "")
	rig.requireNames(t, "the", "")

	rig.upload(t, "shard.log", longText("disk full on shard 3", "calling function flush(): quota exceeded for shard 7\n"+strings.Repeat("a line of padding between the two\n", 100)+"the disk is full again"))
	for _, q := range []string{"quota", "quota full", "full quota exceeded"} {
		results := rig.requireNames(t, q, "", "shard.log")
		if len(results.Items) == 1 && !strings.Contains(results.Items[0].Snippet, "<mark>quota</mark>") {
			t.Errorf("the snippet of %q is %q, want the passage with quota, which the first 64 KiB lack", q, results.Items[0].Snippet)
		}
	}
}

// TestTheListHoldsTheLongFilesOfAProject: a file that belongs to a project and to no issue stands in the list with the
// project as its place, its own name and its link there.
func TestTheListHoldsTheLongFilesOfAProject(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	id := rig.uploadToProject(t, "nightly.log", longText("", "then the quokka stopped"))
	results := rig.requireNames(t, "quokka", "&project=FILES", "nightly.log")
	if len(results.Items) != 1 {
		return
	}
	hit := results.Items[0]
	if want := (model.SearchOwner{Kind: "document", Project: "FILES", Slug: hit.Artifact.Slug, ArtifactID: id, Name: "nightly.log"}); hit.Owner != want || hit.ID != id {
		t.Errorf("the file %s stands under %+v, want %+v", hit.ID, hit.Owner, want)
	}
	if want := "/projects/FILES/documents/" + hit.Artifact.Slug + "?q=quokka"; hit.Href != want {
		t.Errorf("the link is %q, want %q", hit.Href, want)
	}
}

// TestALongFilesSearchOrdersByWordsThenByAge: the file with more of the searched words stands first, a
// rare word outweighs a common one, and files with the same words stand newest first. A page's total counts
// the whole list.
func TestALongFilesSearchOrdersByWordsThenByAge(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	rig.upload(t, "both.log", longText("wallaby", "quokka"))
	rig.upload(t, "rare.log", longText("", "wallaby"))
	older := rig.upload(t, "older.log", longText("", "quokka"))
	rig.upload(t, "newer.log", longText("", "quokka"))

	written := func(id, ago string) {
		if _, err := rig.database.Pool.Exec(t.Context(), `update artifact_versions set created_at = now() - $2::interval where artifact_id = $1`, id, ago); err != nil {
			t.Fatal(err)
		}
	}
	written(older, "-1 hour")
	rig.requireNames(t, "quokka wallaby", "", "both.log", "rare.log", "older.log", "newer.log")
	written(older, "1 hour")
	rig.requireNames(t, "quokka wallaby", "", "both.log", "rare.log", "newer.log", "older.log")
	if page := rig.requireNames(t, "quokka wallaby", "&limit=2&offset=1", "rare.log", "newer.log"); page.Total != 4 || page.Limit != 2 || page.Offset != 1 {
		t.Errorf("the page says total %d, limit %d, offset %d, want 4, 2 and 1", page.Total, page.Limit, page.Offset)
	}
	rig.requireNames(t, "quokka wallaby", "&offset=4")
}

// TestAQuoteAndAMinusHoldOverAWholeLongFile: the file of each row is listed, or not, for the search of
// the row.
func TestAQuoteAndAMinusHoldOverAWholeLongFile(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	log := strings.Repeat("error\n", 300)
	crossing := strings.Repeat("padding\n", filetext.FirstPart/len("padding\n")-2) + "disk f"
	crossing += strings.Repeat(" ", filetext.FirstPart-len(crossing)-2) + "error disk full" + "\n" + strings.Repeat("padding\n", 1000)
	for at, row := range []struct {
		name, text, q string
		listed        bool
	}{
		{"a quote behind the first part", longText("", "an error disk full here"), `"error disk full"`, true},
		{"the words of a quote apart", longText("", "error one full two disk"), `"error disk full"`, false},
		{"a quote in the first part alone", longText("error disk full", "error one full two disk"), `"error disk full"`, false},
		{"a quote in both", longText("error disk full", "error disk full"), `"error disk full"`, false},
		{"a quote whose words the first part holds apart", longText("full error disk", "error disk full"), `"error disk full"`, true},
		{"a quote behind 300 of its words in one piece", longText("", log+"error disk full"), `"error disk full"`, true},
		{"300 words and no quote", longText("", log+"error, one disk, full"), `"error disk full"`, false},
		{"300 words and a longer word", longText("", log+"error disk fullback"), `"error disk full"`, false},
		{"a longer last word that the cuts shorten", longText("", "full\n"+strings.Repeat("error disk fullback \n", 1400)), `"error disk full"`, false},
		{"a longer first word that the cuts shorten", longText("", "error\n"+strings.Repeat("terror disk full\n", 1700)), `"error disk full"`, false},
		{"a quote across markup", longText("", `<b title="a > b">error</b><!-- <i>one</i> --><br/>disk &amp; <script>var one = 1</script> full`), `"error disk full"`, true},
		{"a quote of words in other forms", longText("", "the possibilities died happy"), `"possibility dying happy"`, true},
		{"a quote with a word that no search reads", longText("", "error on the disk"), `"error on the disk"`, true},
		{"a quote across an ask", longText("", "error\n\n:::ask{kind=\"decision\"}\none two\n:::\n\ndisk full"), `"error disk full"`, true},
		{"a quote of a joined word", longText("", "an error-handling disk"), `"error-handling disk"`, true},
		{"a quote across the end of the first part", crossing, `"error disk full"`, true},
		{"a quote first and a word behind", longText("error disk full", "quokka"), `"error disk full" quokka`, true},
		{"a quote that is missing beside a word", longText("error", "quokka"), `"error disk full" quokka`, false},
		{"an or whose second half stands behind", longText("", "quokka"), `"error disk full" OR quokka`, true},
		{"an or whose half the first part holds", longText("quokka", "nothing"), `"error disk full" OR quokka`, false},
		{"an excluded word behind", longText("", "quokka wallaby"), "quokka -wallaby", false},
		{"an excluded word in the first part", longText("wallaby", "quokka"), "quokka -wallaby", false},
		{"an excluded word that is absent", longText("", "quokka"), "quokka -wallaby", true},
		{"an excluded quote in the first part", longText("error disk full", "quokka"), `quokka -"error disk full"`, false},
		{"an excluded quote behind", longText("", "quokka error disk full"), `quokka -"error disk full"`, false},
		{"the words of an excluded quote apart", longText("disk", "quokka error full"), `quokka -"error disk full"`, true},
		{"the words of an excluded quote apart behind", longText("", "quokka error one full two disk"), `quokka -"error disk full"`, true},
		{"an exclusion alone", longText("", "quokka"), "-wallaby", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var want []string
			if row.listed {
				want = []string{fmt.Sprintf("file-%d.log", at)}
			}
			id := rig.upload(t, fmt.Sprintf("file-%d.log", at), row.text)
			results := rig.requireNames(t, row.q, "", want...)
			if row.listed && len(results.Items) == 1 && !strings.Contains(results.Items[0].Snippet, "<mark>") {
				t.Errorf("the snippet is %q, want a marked word", results.Items[0].Snippet)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `delete from file_text_pieces where artifact_id = $1`, id); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestTheLongFilesKeepTheFiltersOfASearch: project, status, author, from, to and kind each keep the files
// they name.
func TestTheLongFilesKeepTheFiltersOfASearch(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	rig.upload(t, "worker.log", longText("", "quokka"))
	earlier, later := url.QueryEscape(time.Now().Add(-time.Hour).Format(time.RFC3339)), url.QueryEscape(time.Now().Add(time.Hour).Format(time.RFC3339))
	for _, filter := range []struct {
		filters string
		kept    bool
	}{
		{"&project=FILES", true}, {"&project=OTHER&project=FILES", true}, {"&project=OTHER", false},
		{"&status=backlog", false}, {"&status=triage", true},
		{"&author=alice", true}, {"&author=bob", false},
		{"&from=" + earlier, true}, {"&from=" + later, false}, {"&to=" + earlier, false}, {"&to=" + later, true},
		{"&kind=document&kind=issue", true}, {"&kind=issue", false},
	} {
		var want []string
		if filter.kept {
			want = []string{"worker.log"}
		}
		rig.requireNames(t, "quokka", filter.filters, want...)
	}
}

// TestTheLongFilesHoldTheTextOfTheLatestVersion: a new version's text finds the file and the earlier
// version's text no longer does, also before the new version's pieces are written, and a deleted file is not
// found.
func TestTheLongFilesHoldTheTextOfTheLatestVersion(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	id := rig.upload(t, "worker.log", longText("", "quokka"))
	testserver.UploadFileVersion(t, rig.handler, rig.issue, "worker.log", "text/plain", []byte(longText("", "wallaby")))
	if earlier := rig.requireNames(t, "quokka", ""); earlier.Total != 0 {
		t.Errorf("the earlier version's text still counts %d files, want none", earlier.Total)
	}
	rig.writePieces(t)
	rig.requireNames(t, "quokka", "")
	rig.requireNames(t, "wallaby", "", "worker.log")

	apitest.MarkDeleted(t, rig.database, id, 1)
	rig.requireNames(t, "wallaby", "")
}

// TestTheLongFilesLeaveOutWhatTheReaderMayNotSee: a file of a private project is in nobody's list, count
// or order but of a person who sees the project.
func TestTheLongFilesLeaveOutWhatTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	rig.upload(t, "worker.log", longText("", "quokka"))
	apitest.SeedExec(t, rig.database, "make the project private", `update projects set owner = 'alice', visibility = $1 where key = 'FILES'`, model.ProjectPrivate)
	if seen := rig.find(t, "alice", "quokka", ""); len(seen.Items) != 1 || seen.Total != 1 {
		t.Errorf("the owner finds %q of %d, want the file", longFileNames(seen), seen.Total)
	}
	if hidden := rig.find(t, "bob", "quokka", ""); len(hidden.Items) != 0 || hidden.Total != 0 || hidden.TotalCapped {
		t.Errorf("another person finds %q of %d, want nothing", longFileNames(hidden), hidden.Total)
	}
}

// TestTheLongFilesAnswerTheSameInEachStateOfRowSecurity: with row security off, with it off and a member
// limited, and with it on, the file of a private project is in the list of the members who see the project
// and of nobody else. The passage is read in the role of requests: with the file's text hidden from that
// role, the list names no file.
func TestTheLongFilesAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newLongFilesRigOn(t, testserver.TestServerOptions{Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest)})
	rig.upload(t, "worker.log", longText("", "quokka"))
	apitest.SeedExec(t, rig.database, "make the project private", `update projects set owner = 'alice', visibility = $1 where key = 'FILES'`, model.ProjectPrivate)
	deps := rig.served.Deps
	testserver.SeedMember(t, rig.database, deps, outsider, "full", "")
	limit := func() {
		testserver.SeedMember(t, rig.database, deps, listed, "restricted", "FILES")
		testserver.SeedMember(t, rig.database, deps, unlisted, "restricted", "")
	}
	testserver.InEachRowSecurityState(t, rig.database, &roles, limit, func(state testserver.RowSecurityState) {
		sees := map[string]bool{"alice": true, outsider: false}
		if state.Policies {
			sees[listed], sees[unlisted] = true, false
		}
		state.RequireRole(t, "the long files", func() {
			for who, want := range sees {
				if seen := rig.find(t, who, "quokka", ""); (len(seen.Items) == 1) != want || (seen.Total == 1) != want {
					t.Errorf("while %s, %s finds %q of %d, want the file: %t", state.Name, who, longFileNames(seen), seen.Total, want)
				}
			}
		})
	})

	storetest.HideFromRequests(t, rig.database, "file_text", `true`)
	if seen := rig.find(t, "alice", "quokka", ""); len(seen.Items) != 0 {
		t.Errorf("with its text hidden from the role of requests, the list still names %q", longFileNames(seen))
	}
}

// TestALongFilesSearchLooksItsWordsUpInTheIndex: a search finds the files of every segment of the index, and reads
// file_text_pieces only through it. PostgreSQL's estimate of a sequential scan leaves out the words of each row, which
// it would read from beside the table, so the search rules that scan out, also where the table is as small as here.
func TestALongFilesSearchLooksItsWordsUpInTheIndex(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	rig.upload(t, "worker.log", longText("", "quokka"))
	apitest.SeedExec(t, rig.database, "put the next file in the fourth segment", `select setval('file_text_pieces_files', 2999)`)
	rig.upload(t, "later.log", longText("", "quokka"))
	apitest.SeedExec(t, rig.database, "tell PostgreSQL how small the table is", `analyze file_text_pieces`)
	var plans apitest.ReportedPlans
	rig.handler, _, _, _ = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Files: filestest.NewMemory(), Store: apitest.ExplainedStoreOf(t, rig.database, 4, plans.Notice),
	})
	plans.TakeStatements(t)
	rig.requireNames(t, "quokka", "", "later.log", "worker.log")
	lookups := 0
	for _, statement := range plans.TakeStatements(t) {
		if !strings.Contains(statement.Text, "part_words") {
			continue
		}
		for _, read := range explaintest.ScanReads(t, statement.Plan) {
			switch {
			case read.Relation != "file_text_pieces" || read.Node.Type == "Bitmap Heap Scan":
			case read.Node.Type == "Bitmap Index Scan" && read.Node.Index == "file_text_pieces_part_words":
				lookups++
			default:
				t.Errorf("the search reads the pieces by %s, want only look-ups in the index of their words", read.Node)
			}
		}
	}
	if lookups == 0 {
		t.Error("the search looked no word up in the index of the words")
	}
}

// TestAQuoteHasAsLongAsASearchOfTheResults: the reads that find the files have three seconds, and those that look for a
// quoted phrase in the files' texts have what is left of the limit of a search of the results.
func TestAQuoteHasAsLongAsASearchOfTheResults(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	rig.upload(t, "worker.log", longText("", "then the quokka stopped"))
	recorder := &storetest.StatementRecorder{}
	rig.handler, _, _, _ = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Files: filestest.NewMemory(), Store: storetest.TracedStore(t, rig.database, recorder),
	})
	for q, mostPastThreeSeconds := range map[string]bool{"quokka stopped": false, `"quokka stopped"`: true} {
		mark := len(recorder.Statements())
		rig.requireNames(t, q, "", "worker.log")
		var most time.Duration
		for _, statement := range recorder.Statements()[mark:] {
			if limit, rest, _ := strings.Cut(strings.TrimPrefix(statement, "set local statement_timeout = "), ";"); strings.Contains(rest, "enable_seqscan") {
				milliseconds, err := strconv.Atoi(limit)
				if err != nil {
					t.Fatalf("the limit of %q: %v", statement, err)
				}
				most = max(most, time.Duration(milliseconds)*time.Millisecond)
			}
		}
		if most == 0 || most > searchkit.SearchStatementBound || (most > 3*time.Second) != mostPastThreeSeconds {
			t.Errorf("a read of the long files of %s has up to %s, want past 3s: %t, and at most %s", q, most, mostPastThreeSeconds, searchkit.SearchStatementBound)
		}
	}
}

// TestTheLongFilesSayHowFarTheyWereRead: the list says that the server searches no files, that the time
// ran out, and that stored files still wait for their pieces. It says that it reads 1 MiB of each file
// where none of these holds and it was asked for files.
func TestTheLongFilesSayHowFarTheyWereRead(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	id := rig.upload(t, "worker.log", longText("", "quokka"))
	requireBytes := func(what string, results search.LongFileSearchResults, want int) {
		t.Helper()
		if results.FileBytesSearched != want {
			t.Errorf("the list %s says file_bytes_searched %d, want %d", what, results.FileBytesSearched, want)
		}
	}
	requireBytes("of every file", rig.requireNames(t, "quokka", "", "worker.log"), filetext.TextLimit)
	requireBytes("of comments alone", rig.requireNames(t, "quokka", "&kind=comment"), 0)

	apitest.SeedExec(t, rig.database, "owe the file as one stored before", `insert into file_text_pieces_owed (artifact_id, owed_at, stored_before) values ($1, now(), true)`, id)
	filling := rig.requireNames(t, "quokka", "", "worker.log")
	if !filling.Filling {
		t.Error("the list does not say that a stored file waits for its pieces")
	}
	requireBytes("while a stored file waits", filling, 0)
	apitest.SeedExec(t, rig.database, "owe no file", `delete from file_text_pieces_owed`)

	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `lock table file_text_pieces in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	(*api.ServerSearchBoundForTest(rig.served)) = 100 * time.Millisecond
	late := rig.find(t, "alice", "quokka", "")
	if late.State != search.LongFilesTimedOut || !late.TotalCapped {
		t.Errorf("the list out of time is in state %q, capped %t, want %q and capped", late.State, late.TotalCapped, search.LongFilesTimedOut)
	}
	requireBytes("out of time", late, 0)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	rig.database.FileSearch = store.FileSearchOff
	off := rig.find(t, "alice", "quokka", "")
	if off.State != search.LongFilesOff || len(off.Items) != 0 {
		t.Errorf("the list of a server that searches no files is %q in state %q, want none and %q", longFileNames(off), off.State, search.LongFilesOff)
	}
	requireBytes("of a server that searches no files", off, 0)
}

// TestAHitSaysHowFarItsFileIsSearchedWithTheLongFiles: a hit in a file longer than 64 KiB says how large the file is
// and, once the pieces of its latest version are written, that the list reads 1 MiB of it. A file in the list says both.
func TestAHitSaysHowFarItsFileIsSearchedWithTheLongFiles(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	require := func(when string, hit displaymodel.SearchResult, searched, listed, size int) {
		t.Helper()
		if hit.FileBytesSearched != searched || hit.FileBytesListed != listed || hit.FileSize != int64(size) {
			t.Errorf("the hit %s says searched %d, listed %d, size %d, want %d, %d, %d", when, hit.FileBytesSearched, hit.FileBytesListed, hit.FileSize, searched, listed, size)
		}
	}
	found := func(id string) displaymodel.SearchResult {
		t.Helper()
		hit, ok := searchFileHit(t, rig.handler, "marmoset", id)
		if !ok {
			t.Fatalf("a search for a word of the first 64 KiB does not find the file %s", id)
		}
		return hit
	}
	text := longText("the marmoset starts", "the quokka stopped")
	id, _ := testserver.UploadFileVersion(t, rig.handler, rig.issue, "worker.log", "text/plain", []byte(text))
	require("before the pieces", found(id), filetext.SearchLimit, 0, len(text))
	rig.writePieces(t)
	require("with the pieces", found(id), filetext.SearchLimit, filetext.TextLimit, len(text))

	longer := text + strings.Repeat("a line of padding between the two\n", 40_000)
	testserver.UploadFileVersion(t, rig.handler, rig.issue, "worker.log", "text/plain", []byte(longer))
	require("with the pieces of the version before", found(id), filetext.SearchLimit, 0, len(longer))
	rig.writePieces(t)
	require("in a file of more than 1 MiB", found(id), filetext.SearchLimit, filetext.TextLimit, len(longer))
	if results := rig.requireNames(t, "quokka", "", "worker.log"); len(results.Items) == 1 {
		require("in the list", results.Items[0], 0, filetext.TextLimit, len(longer))
	}

	short, _ := testserver.UploadFileVersion(t, rig.handler, rig.issue, "short.log", "text/plain", []byte("the marmoset is in a short file\n"))
	require("in a short file", found(short), 0, 0, 0)
}

// TestTheListShowsTheBestPassageOfALongFile: the passage is the one with the most of the words that the first
// 64 KiB lack, and a quote's passage holds the quote, also where an earlier part holds some of the words.
func TestTheListShowsTheBestPassageOfALongFile(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	between := "\n" + strings.Repeat("a line of padding between the two\n", 2000)
	rig.upload(t, "words.log", longText("", "the wallaby alone"+between+"the quokka beside the wallaby"))
	rig.upload(t, "quote.log", longText("", "error one full two disk"+between+"an error disk full here"))
	for q, want := range map[string]string{
		"wallaby quokka":    "<mark>quokka</mark> beside the <mark>wallaby</mark>",
		`"error disk full"`: "an <mark>error</mark> <mark>disk</mark> <mark>full</mark> here",
	} {
		results := rig.find(t, "alice", q, "")
		if len(results.Items) != 1 || !strings.Contains(results.Items[0].Snippet, want) {
			t.Errorf("the long files of %s are %+v, want one with the passage %q", q, results.Items, want)
		}
	}
}

type secondRoundOutOfTime struct {
	holder *pgxpool.Conn
	rounds atomic.Int32
	errs   chan error
}

type outOfTimeKey struct{}

func (s *secondRoundOutOfTime) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "select c.file, c.probe") || s.rounds.Add(1) != 2 {
		return ctx
	}
	_, held := s.holder.Exec(ctx, `begin; lock table file_text in access exclusive mode`)
	_, limited := conn.PgConn().Exec(ctx, `set local statement_timeout = 1`).ReadAll()
	s.errs <- errors.Join(held, limited)
	return context.WithValue(ctx, outOfTimeKey{}, true)
}

func (s *secondRoundOutOfTime) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(outOfTimeKey{}) != nil {
		_, err := s.holder.Exec(ctx, `rollback`)
		s.errs <- err
	}
}

// TestAQuoteOutOfTimeListsTheFilesFoundBefore: the texts are read for a quote in rounds of files. Where the time runs out
// in the second round, the list holds the files of the first and says that it was cut short.
func TestAQuoteOutOfTimeListsTheFilesFoundBefore(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	for at := range 9 {
		rig.upload(t, fmt.Sprintf("file-%d.log", at), longText("", "an error disk full here"))
	}
	holder, err := rig.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	late := &secondRoundOutOfTime{holder: holder, errs: make(chan error, 2)}
	rig.handler, _, _, _ = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Files: filestest.NewMemory(), Store: storetest.TracedStore(t, rig.database, late),
	})
	results := rig.find(t, "alice", `"error disk full"`, "&limit=20")
	close(late.errs)
	for err := range late.errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(results.Items) != 8 || results.State != search.LongFilesTimedOut || !results.TotalCapped {
		t.Errorf("the list holds %q in state %q, capped %t, want 8 files in state %q, capped",
			longFileNames(results), results.State, results.TotalCapped, search.LongFilesTimedOut)
	}
}

// TestAFullPageOfAQuoteSaysThatMoreFilesCanMatch: a page of a quote that is full before every file is read says so.
func TestAFullPageOfAQuoteSaysThatMoreFilesCanMatch(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	for at := range 9 {
		rig.upload(t, fmt.Sprintf("file-%d.log", at), longText("", "an error disk full here"))
	}
	if page := rig.find(t, "alice", `"error disk full"`, "&limit=1"); len(page.Items) != 1 || !page.TotalCapped {
		t.Errorf("the first page of the quote holds %d files, capped %t, want 1 and capped", len(page.Items), page.TotalCapped)
	}
	if all := rig.find(t, "alice", `"error disk full"`, "&limit=20"); all.Total != 9 || all.TotalCapped {
		t.Errorf("the whole list says total %d, capped %t, want 9 and not capped", all.Total, all.TotalCapped)
	}
}
