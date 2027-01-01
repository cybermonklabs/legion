package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	largeProject          = "LGE"
	largeProjectIndex     = 100
	largeCount            = 20
	largeDocumentsMost    = 1000
	largeEditedSpecsShare = 0.058
	largeDocumentName     = "discussed"
	largeSession          = "ses-large-seed"
	largePointWords       = 28
	largeQuestionEvery    = 3
	largeReplyEvery       = 4
	largeProgressEvery    = 2000
)

type sizePoint struct{ share, size float64 }

var (
	largeCommentSizes  = []sizePoint{{0, 5}, {0.1, 27}, {0.25, 151}, {0.5, 538}, {0.75, 1398}, {0.9, 2597}, {0.99, 4393}, {1, 4393}}
	largeDocumentSizes = []sizePoint{{0, 2}, {0.1, 5}, {0.25, 28}, {0.5, 184}, {0.75, 480}, {0.9, 998}, {0.99, 2311}, {1, 2311}}
	largeAskSizes      = []sizePoint{{0, 0}, {0.25, 0}, {0.5, 2}, {0.75, 30}, {0.9, 115}, {0.99, 308}, {1, 308}}
	largeBlockSizes    = []sizePoint{{0, 10}, {0.1, 24}, {0.25, 43}, {0.5, 135}, {0.75, 762}, {0.9, 1601}, {0.95, 2293}, {0.99, 2671}, {1, 2671}}
	largeTexts         = [largeCount]int{0, 0, 0, 1, 1, 2, 2, 3, 4, 5, 6, 8, 10, 13, 17, 23, 32, 47, 75, 177}
	largeEditedSpecs   = []int{9, 10, 12}
)

func sizeAt(points []sizePoint, share float64) int {
	for i := 1; i < len(points); i++ {
		if from, to := points[i-1], points[i]; share <= to.share {
			return int(from.size + (to.size-from.size)*(share-from.share)/(to.share-from.share) + 0.5)
		}
	}
	return int(points[len(points)-1].size)
}

type largeIssue struct {
	Key        string `json:"key"`
	SpecID     string `json:"spec_id"`
	DocumentID string `json:"document_id"`
	Comments   int    `json:"comments"`
	Documents  int    `json:"documents"`
	Asks       int    `json:"asks"`
	Blocks     int    `json:"document_blocks"`
	Texts      int    `json:"document_texts"`
	EditedSpec bool   `json:"edited_spec,omitempty"`
}

func largePlan() []largeIssue {
	plan := make([]largeIssue, largeCount)
	for i := range plan {
		share := (float64(i) + 0.5) / largeCount
		plan[i] = largeIssue{Comments: sizeAt(largeCommentSizes, share), Documents: min(sizeAt(largeDocumentSizes, share), largeDocumentsMost),
			Asks: sizeAt(largeAskSizes, share), Blocks: sizeAt(largeBlockSizes, share), Texts: largeTexts[i], EditedSpec: slices.Contains(largeEditedSpecs, i)}
	}
	return plan
}

func largeQuote(key string, point int) string { return fmt.Sprintf("Point %s-P%d holds", key, point) }

func largeDocument(key string, blocks, revision int) string {
	r := rand.New(rand.NewPCG(uint64(blocks), 46))
	var b strings.Builder
	fmt.Fprintf(&b, "# Discussed document of %s\n", key)
	for point := 1; point < blocks-1; point++ {
		fmt.Fprintf(&b, "\n%s. %s.\n", largeQuote(key, point), sentence(r, largePointWords))
	}
	fmt.Fprintf(&b, "\nRevision %d.\n", revision)
	return b.String()
}

func runSeedLarge(args []string) error {
	fs := newCommandFlagSet("seed-large", "-out <large.json> [flags]", "Adds issues of production's size to the seed through the Dispatch API: "+
		fmt.Sprint(largeCount)+" issues of a project of their own,\nwith the comments, documents, questions and the much-edited document of the issues that production's readers open.\n"+
		"large.json holds their keys and the ids of the documents that overload-mix names in a mix.")
	var ef endpointFlags
	ef.register(fs)
	out := fs.String("out", "", "file for the keys and ids (required)")
	workers := fs.Int("workers", 16, "concurrent writers")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *out == "" || *workers < 1 || fs.NArg() > 0 {
		return errors.New("-out is required, -workers must be at least 1, and the command takes flags only")
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	a := newAPI(ep.dispatch, ep.token, 64)
	a.client.Timeout = refTimeout
	issues, err := seedLarge(ctx, a, *workers)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(issues, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(*out, b, 0o644)
}

func seedLarge(ctx context.Context, a *api, workers int) ([]largeIssue, error) {
	res := a.callRetry(ctx, "POST", "/api/v1/projects", who{person: seedPerson}, map[string]any{"key": largeProject, "name": "Load " + largeProject})
	if !res.ok() && res.status != http.StatusConflict {
		return nil, fmt.Errorf("create project %s: %d %s %v", largeProject, res.status, trunc(res.body), res.err)
	}
	if err := seedProjectDocuments(ctx, a, largeProject, largeProjectIndex); err != nil {
		return nil, err
	}
	w := &largeWriter{askSeedWriter: askSeedWriter{api: a}, started: time.Now()}
	issues := largePlan()
	slugs := make([]string, len(issues))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for i := range issues {
		g.Go(func() (err error) {
			slugs[i], err = w.issue(gctx, i, &issues[i])
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var writes []func(context.Context) error
	for i, is := range issues {
		writes = append(writes, func(ctx context.Context) error { return w.texts(ctx, is, slugs[i]) })
		for n := range is.Comments - is.Texts {
			writes = append(writes, func(ctx context.Context) error { return w.comment(ctx, is.Key, n) })
		}
		for n := range is.Documents {
			writes = append(writes, func(ctx context.Context) error { return w.document(ctx, is.Key, n) })
		}
		for n := range is.Asks {
			writes = append(writes, func(ctx context.Context) error { return w.ask(ctx, is.Key, n) })
		}
	}
	rand.New(rand.NewPCG(largeCount, 47)).Shuffle(len(writes), func(i, j int) { writes[i], writes[j] = writes[j], writes[i] })
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for _, write := range writes {
		if gctx.Err() != nil {
			break
		}
		g.Go(func() error {
			if err := write(gctx); err != nil {
				return err
			}
			if n := w.done.Add(1); n%largeProgressEvery == 0 {
				newLogger("seed-large").Printf("%d of %d writes in %s", n, len(writes), time.Since(w.started).Round(time.Second))
			}
			return nil
		})
	}
	return issues, g.Wait()
}

type largeWriter struct {
	askSeedWriter
	started time.Time
	done    atomic.Int64
}

func (w *largeWriter) issue(ctx context.Context, i int, is *largeIssue) (slug string, err error) {
	made, err := seedIssueWith(ctx, w.api, largeSession, largeProject, largeProjectIndex, seedWorkEvery*(i+1), 2, false)
	if err != nil {
		return "", err
	}
	is.Key, is.SpecID = made.Key, made.ArtifactID
	path := "/api/v1/issues/" + is.Key + "/artifacts"
	document, err := w.upload(ctx, path, largeDocumentName, largeDocument(is.Key, is.Blocks, 1))
	if err != nil {
		return "", err
	}
	is.DocumentID = document.ID
	if err := w.revise(ctx, document.ID, path, largeDocumentName+".md", largeDocument(is.Key, is.Blocks, 2)); err != nil {
		return "", err
	}
	if !is.EditedSpec {
		return document.Slug, nil
	}
	var spec documentText
	if err := w.request(ctx, "GET", "/api/v1/artifacts/"+is.SpecID+"/text", who{}, nil, &spec); err != nil {
		return "", err
	}
	return document.Slug, w.revise(ctx, is.SpecID, path, specName, strings.TrimRight(spec.Markdown, "\n")+"\n\nRevision 2.\n")
}

func (w *largeWriter) revise(ctx context.Context, id, path, name, content string) error {
	token, err := refDocumentToken(ctx, w.api, id)
	if err != nil {
		return err
	}
	return w.request(ctx, "POST", path, who{}, map[string]any{"name": name, "content": content, "precondition": map[string]any{"document": token}}, nil)
}

func largeComment(key string, n int) string {
	body := sentence(rand.New(rand.NewPCG(uint64(n), 48)), 25)
	if n%largeQuestionEvery == 0 {
		return fmt.Sprintf("%s, as #point-%d of %s says.", body, n, key)
	}
	return body + "."
}

func (w *largeWriter) comment(ctx context.Context, key string, n int) error {
	return w.request(ctx, "POST", "/api/v1/issues/"+key+"/comments", who{}, map[string]any{"body": largeComment(key, n)}, nil)
}

func (w *largeWriter) texts(ctx context.Context, is largeIssue, slug string) error {
	first := ""
	for n := range is.Texts {
		body := map[string]any{"body": largeComment(is.Key, n)}
		if n%largeReplyEvery == largeReplyEvery-1 {
			body["reply_to"] = first
		} else {
			body["anchor"] = map[string]any{"artifact": slug, "quote": largeQuote(is.Key, 1+n%max(1, is.Blocks-2))}
		}
		var made struct {
			ID string `json:"id"`
		}
		if err := w.request(ctx, "POST", "/api/v1/issues/"+is.Key+"/comments", who{}, body, &made); err != nil {
			return err
		}
		if _, replied := body["reply_to"]; !replied {
			first = made.ID
		}
	}
	return nil
}

func (w *largeWriter) document(ctx context.Context, key string, n int) error {
	content := fmt.Sprintf("# Note %d of %s\n\n%s.\n", n, key, sentence(rand.New(rand.NewPCG(uint64(n), 49)), 30))
	_, err := w.upload(ctx, "/api/v1/issues/"+key+"/artifacts", fmt.Sprintf("note-%d", n), content)
	return err
}

func (w *largeWriter) ask(ctx context.Context, key string, n int) error {
	_, err := w.writeAsk(ctx, "/api/v1/issues/"+key, &plannedAsk{question: 120 + n%200, answers: rankedCount{count: 1}, answerBytes: []int{80}})
	return err
}

func runOverloadMix(args []string) error {
	fs := newCommandFlagSet("overload-mix", "-mix <mix.json> -large <large.json> -out <file>",
		"Writes a mix whose reads of an issue, uploads, comments and edits go to the issues and documents that seed-large made,\nin the proportions of production's reads and edits.")
	mix := fs.String("mix", "", "the mix file (required)")
	large := fs.String("large", "", "large.json of seed-large (required)")
	out := fs.String("out", "", "file for the mix that names them (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *mix == "" || *large == "" || *out == "" || fs.NArg() > 0 {
		return errors.New("-mix, -large and -out are required, and the command takes flags only")
	}
	raw, err := os.ReadFile(*large)
	if err != nil {
		return err
	}
	var issues []largeIssue
	if err := json.Unmarshal(raw, &issues); err != nil {
		return fmt.Errorf("-large %s: %w", *large, err)
	}
	if raw, err = os.ReadFile(*mix); err != nil {
		return err
	}
	named, routes, err := largeMix(raw, issues)
	if err != nil {
		return fmt.Errorf("-mix %s: %w", *mix, err)
	}
	fmt.Printf("overload-mix: %d routes of %s name the %d large issues or their documents\n", routes, filepath.Base(*mix), len(issues))
	return os.WriteFile(*out, named, 0o644)
}

func largeMix(raw []byte, issues []largeIssue) ([]byte, int, error) {
	if len(issues) == 0 {
		return nil, 0, errors.New("no large issue")
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, 0, err
	}
	var routes []map[string]json.RawMessage
	if err := json.Unmarshal(doc["routes"], &routes); err != nil {
		return nil, 0, fmt.Errorf("routes: %w", err)
	}
	changed := 0
	for _, route := range routes {
		var method, path string
		var keys []mixKeySpread
		if err := errors.Join(json.Unmarshal(route["method"], &method), json.Unmarshal(route["route"], &path)); err != nil {
			return nil, 0, err
		}
		spread, ok := largeSpread(method, path, issues)
		if !ok {
			continue
		}
		if held := route["keys"]; len(held) > 0 {
			if err := json.Unmarshal(held, &keys); err != nil {
				return nil, 0, fmt.Errorf("keys of %s %s: %w", method, path, err)
			}
		}
		keys = append(slices.DeleteFunc(keys, func(k mixKeySpread) bool { return k.Hole == spread.Hole }), spread)
		b, err := json.Marshal(keys)
		if err != nil {
			return nil, 0, err
		}
		route["keys"] = b
		changed++
	}
	b, err := json.Marshal(routes)
	if err != nil {
		return nil, 0, err
	}
	doc["routes"] = b
	named, err := json.Marshal(doc)
	return named, changed, err
}

func largeSpread(method, route string, issues []largeIssue) (mixKeySpread, bool) {
	mount := method + " " + route
	if strings.HasPrefix(mount, "POST ") && strings.HasSuffix(route, "/artifacts/{id}/edits") {
		spread := mixKeySpread{Hole: "id"}
		specs := 0
		for _, is := range issues {
			if is.EditedSpec {
				specs++
			}
		}
		documents := 1.0
		if specs > 0 {
			documents -= largeEditedSpecsShare
		}
		for _, is := range issues {
			spread.Top = append(spread.Top, mixKeyWeight{Key: is.DocumentID, Weight: documents / float64(len(issues))})
			if is.EditedSpec {
				spread.Top = append(spread.Top, mixKeyWeight{Key: is.SpecID, Weight: largeEditedSpecsShare / float64(specs)})
			}
		}
		spread.Distinct = len(spread.Top)
		return spread, true
	}
	if !slices.Contains(routeHoles(route), "key") {
		return mixKeySpread{}, false
	}
	if resolver, _ := holeResolver(route, "key"); resolver != resolveIssue {
		return mixKeySpread{}, false
	}
	read := method == http.MethodGet && entryCorrelationOf(method, route) == correlateNone
	if !read && mount != mixIssueUploadRoute && mount != mixCommentRoute {
		return mixKeySpread{}, false
	}
	spread := mixKeySpread{Hole: "key", Distinct: len(issues)}
	for _, is := range issues {
		spread.Top = append(spread.Top, mixKeyWeight{Key: is.Key, Weight: 1 / float64(len(issues))})
	}
	return spread, true
}

type versionTexts struct {
	Spec            bool
	Versions, Texts int
}

func runOverloadTexts(args []string) error {
	fs := newCommandFlagSet("overload-texts", "-pg-file <file> -from <time> -to <time>",
		"Counts the comments, questions and messages that the server reads again after each new version of a document written between two times.")
	pgFile := fs.String("pg-file", "", "file with the Postgres URL (required)")
	from := fs.String("from", "", "start, RFC 3339 (required)")
	to := fs.String("to", "", "end, RFC 3339 (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	start, err := time.Parse(time.RFC3339, *from)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	end, err := time.Parse(time.RFC3339, *to)
	if err != nil {
		return fmt.Errorf("-to: %w", err)
	}
	if pg == "" || fs.NArg() > 0 {
		return errors.New("-pg-file is required, and the command takes flags only")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	documents, err := textsReadAgain(ctx, conn, start, end)
	if err != nil {
		return err
	}
	_, err = os.Stdout.WriteString(textsMarkdown(documents))
	return err
}

func textsReadAgain(ctx context.Context, q store.Queryer, from, to time.Time) ([]versionTexts, error) {
	rows, err := q.Query(ctx, `select v.artifact_id::text, a.is_primary, count(*)::int from public.artifact_versions v
		join public.artifacts a on a.id = v.artifact_id where v.created_at >= $1 and v.created_at < $2 group by 1, 2 order by 1`, from, to)
	if err != nil {
		return nil, fmt.Errorf("the new versions: %w", err)
	}
	var ids []string
	var out []versionTexts
	var id string
	var d versionTexts
	if _, err := pgx.ForEachRow(rows, []any{&id, &d.Spec, &d.Versions}, func() error {
		ids, out = append(ids, id), append(out, d)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("the new versions: %w", err)
	}
	for i, id := range ids {
		sources, err := refs.ScopeSources(ctx, q, id)
		if err != nil {
			return nil, err
		}
		for _, source := range sources {
			if source.Kind != "artifact" {
				out[i].Texts++
			}
		}
	}
	return out, nil
}

func textsMarkdown(documents []versionTexts) string {
	var b bytes.Buffer
	b.WriteString("\n## Texts that the server reads again for a new version\n\n| Documents | New versions | Texts for each new version | Most for one |\n| --- | --- | --- | --- |\n")
	for _, part := range []struct {
		name string
		of   func(versionTexts) bool
	}{{"specs", func(d versionTexts) bool { return d.Spec }}, {"other documents", func(d versionTexts) bool { return !d.Spec }}, {"all", func(versionTexts) bool { return true }}} {
		versions, texts, most := 0, 0, 0
		for _, d := range documents {
			if part.of(d) {
				versions, texts, most = versions+d.Versions, texts+d.Versions*d.Texts, max(most, d.Texts)
			}
		}
		fmt.Fprintf(&b, "| %s | %d | %.1f | %d |\n", part.name, versions, float64(texts)/max(float64(versions), 1), most)
	}
	return b.String()
}
