//go:build testhooks

package artifacts_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	if _, err := database.OweFilePiecesOfStoredFiles(t.Context()); err != nil {
		t.Fatalf("look for the files stored before: %v", err)
	}
	return longFilesRig{handler: handler, database: database, served: served, issue: testserver.FileIssue(t, handler)}
}

func longText(first, behind string) string {
	const line = "a line of padding between the two\n"
	return first + "\n" + strings.Repeat(line, filetext.FirstPart/len(line)+1) + strings.Repeat(line, 1000) + behind + "\n" + strings.Repeat(line, 1000)
}

func (rig longFilesRig) lockPieces(t *testing.T) (release func()) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release = func() { _ = holder.Rollback(ctx) }
	t.Cleanup(release)
	if _, err := holder.Exec(ctx, `lock table file_text_pieces in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	return release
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
	if response := apitest.MultipartRequest(t, rig.handler, "/api/v1/projects/FILES/artifacts", map[string]string{"name": "project.log"}, "project.log", "text/plain", []byte(longText("", "the numbat")), "alice"); response.Code != http.StatusCreated {
		t.Fatalf("upload a file of the project: status %d: %s", response.Code, response.Body.String())
	}
	rig.writePieces(t)
	for _, hit := range rig.requireNames(t, "numbat", "", "project.log").Items {
		if want := "/projects/FILES/documents/" + hit.Artifact.Slug + "?q=numbat"; hit.Href != want || hit.Owner.Kind != "document" || hit.Owner.Project != "FILES" || hit.Issue != nil {
			t.Errorf("the hit of the project's file is %+v, want the document of FILES at %s", hit, want)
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

// TestTheLongFilesSayHowFarTheyWereRead: a list that was read to its end says that it reads 1 MiB of each file, and one
// that was not, or that was asked for no files, says no number. It says that files wait for their pieces once one has for
// more than ten seconds, a new one or one stored before, and until a worker has looked for the stored ones.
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

	requireWaiting := func(what string, filling bool) {
		t.Helper()
		results := rig.requireNames(t, "quokka", "", "worker.log")
		if results.Filling != filling {
			t.Errorf("the list %s says filling %t, want %t", what, results.Filling, filling)
		}
		requireBytes(what, results, filetext.TextLimit)
	}
	apitest.SeedExec(t, rig.database, "owe the file as one that comes now", `insert into file_text_pieces_owed (artifact_id, owed_at) values ($1, now() + interval '1 minute')`, id)
	requireWaiting("while a new file waits", false)
	apitest.SeedExec(t, rig.database, "let it wait", `update file_text_pieces_owed set owed_at = now() - interval '11 seconds'`)
	requireWaiting("while a new file has waited for 11 seconds", true)
	apitest.SeedExec(t, rig.database, "owe the file as one stored before", `update file_text_pieces_owed set stored_before = true`)
	requireWaiting("while a stored file waits", true)
	apitest.SeedExec(t, rig.database, "owe no file", `delete from file_text_pieces_owed`)
	apitest.SeedExec(t, rig.database, "no worker has looked for the files stored before", `update file_text_pieces_fill set stored_files_owed = false`)
	requireWaiting("before a worker's first look", true)
	if _, err := rig.database.OweFilePiecesOfStoredFiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireWaiting("once a worker has looked", false)

	release := rig.lockPieces(t)
	(*api.ServerSearchBoundForTest(rig.served)) = 100 * time.Millisecond
	late := rig.find(t, "alice", "quokka", "")
	if late.State != search.LongFilesTimedOut || !late.TotalCapped {
		t.Errorf("the list out of time is in state %q, capped %t, want %q and capped", late.State, late.TotalCapped, search.LongFilesTimedOut)
	}
	requireBytes("out of time", late, 0)
	release()

	rig.database.FileSearch = store.FileSearchOff
	off := rig.find(t, "alice", "quokka", "")
	if off.State != search.LongFilesOff || len(off.Items) != 0 {
		t.Errorf("the list of a server that searches no files is %q in state %q, want none and %q", longFileNames(off), off.State, search.LongFilesOff)
	}
	requireBytes("of a server that searches no files", off, 0)
}

// TestASearchForOnlyAKeyReadsNoFile: a search whose whole text is an issue's key lists what references the issue, so no
// file is found by it and neither answer says how much of a file is searched. In quotes the key is a text like any other,
// and so is a key of no project.
func TestASearchForOnlyAKeyReadsNoFile(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	id := rig.upload(t, "worker.log", longText("", "the run of "+rig.issue+" and of NONE-7 stopped"))
	apitest.SeedExec(t, rig.database, "another file waits", `insert into file_text_pieces_owed (artifact_id, owed_at) values ($1, now() - interval '1 hour')`, id)
	for _, c := range []struct {
		q     string
		names []string
		bytes int
	}{
		{rig.issue, nil, 0},
		{`"` + rig.issue + `"`, []string{"worker.log"}, filetext.TextLimit},
		{"NONE-7", []string{"worker.log"}, filetext.TextLimit},
	} {
		list := rig.requireNames(t, c.q, "", c.names...)
		if list.FileBytesSearched != c.bytes || list.Filling != (c.bytes > 0) {
			t.Errorf("the long files of %s say file_bytes_searched %d, filling %t, want %d and %t", c.q, list.FileBytesSearched, list.Filling, c.bytes, c.bytes > 0)
		}
		for _, path := range []string{"/api/v1/search?q=", "/api/v2/search-results?q="} {
			response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, path+url.QueryEscape(c.q), nil, "alice")
			apitest.Succeeded(t, "search for a key", response)
			results := apitest.DecodeBody[struct {
				FileBytesSearched int `json:"file_bytes_searched"`
			}](t, response)
			if want := min(c.bytes, filetext.SearchLimit); results.FileBytesSearched != want {
				t.Errorf("%s%s says file_bytes_searched %d, want %d", path, c.q, results.FileBytesSearched, want)
			}
		}
	}
}

// TestAHitSaysHowFarItsFileIsSearchedWithTheLongFiles: a hit in a file longer than 64 KiB says how large the file is
// and, once the pieces of its latest version are written, that the list reads 1 MiB of it. A file in the list says both.
// While the pieces cannot be read, the results come without waiting out their own time, and the hit leaves the list out.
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

	rig.lockPieces(t)
	began := time.Now()
	require("while the pieces are locked", found(id), filetext.SearchLimit, 0, len(longer))
	if took := time.Since(began); took > searchkit.SearchStatementBound/2 {
		t.Errorf("a search took %s while the pieces are locked, so it waited for them", took)
	}
}

// TestTheListShowsTheBestPassageOfALongFile: the passage is the one with the most of the words that the first
// 64 KiB lack, and a quote's passage holds the quote, also where an earlier part holds some of the words or words
// that begin alike.
func TestTheListShowsTheBestPassageOfALongFile(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	between := "\n" + strings.Repeat("a line of padding between the two\n", 2000)
	rig.upload(t, "words.log", longText("", "the wallaby alone"+between+"the quokka beside the wallaby"))
	rig.upload(t, "quote.log", longText("", "error one full two disk"+between+"an error disk full here"))
	rig.upload(t, "likeness.log", longText("", "a table for a narwhal\n"+strings.Repeat("a line of padding between the two\n", 100)+"the narwhal is tall"))
	for q, want := range map[string]string{
		"wallaby quokka":    "<mark>quokka</mark> beside the <mark>wallaby</mark>",
		`"error disk full"`: "an <mark>error</mark> <mark>disk</mark> <mark>full</mark> here",
		"narwhal tall":      "the <mark>narwhal</mark> is <mark>tall</mark>",
	} {
		results := rig.find(t, "alice", q, "")
		if len(results.Items) != 1 || !strings.Contains(results.Items[0].Snippet, want) {
			t.Errorf("the long files of %s are %+v, want one with the passage %q", q, results.Items, want)
		}
	}
}

// TestAFullPageOfAQuoteSaysThatMoreFilesCanMatch: a page of a quote that is full before every file is read says so,
// and one whose time runs out lists the files found before.
func TestAFullPageOfAQuoteSaysThatMoreFilesCanMatch(t *testing.T) {
	t.Parallel()
	rig := newLongFilesRig(t)
	for at := range 9 {
		rig.upload(t, fmt.Sprintf("file-%d.log", at), longText("", fmt.Sprintf("an error disk full in file %d", at)))
	}
	if page := rig.find(t, "alice", `"error disk full"`, "&limit=1"); len(page.Items) != 1 || !page.TotalCapped {
		t.Errorf("the first page of the quote holds %d files, capped %t, want 1 and capped", len(page.Items), page.TotalCapped)
	}
	if all := rig.find(t, "alice", `"error disk full"`, "&limit=20"); all.Total != 9 || all.TotalCapped {
		t.Errorf("the whole list says total %d, capped %t, want 9 and not capped", all.Total, all.TotalCapped)
	}

	apitest.SeedExec(t, rig.database, "keep the reader of a text", `alter function search_document_text(text) rename to search_document_text_kept`)
	apitest.SeedExec(t, rig.database, "end each read of the oldest file as a statement out of time ends", `
		create function public.search_document_text(markdown text) returns text language plpgsql immutable as $$
		begin
		  if markdown like '%in file 0%' then raise exception 'out of time' using errcode = 'query_canceled'; end if;
		  return public.search_document_text_kept(markdown);
		end $$`)
	if found := rig.find(t, "alice", `"error disk full"`, "&limit=20"); found.State != search.LongFilesTimedOut || len(found.Items) != 8 || !found.TotalCapped {
		t.Errorf("the list out of time is in state %q with %d files, capped %t, want %q, the 8 read before and capped", found.State, len(found.Items), found.TotalCapped, search.LongFilesTimedOut)
	}
}
