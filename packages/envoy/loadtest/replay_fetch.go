package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	replayPageLimit    = 200
	replayPageSlack    = 10 * time.Minute
	replayMaxConc      = 4
	replayListReadings = 3
)

func runReplayFetch(args []string) error {
	fl := newCommandFlagSet("replay-fetch", "-project <key> -at <time> -until <time> -out <dir> [flags]", `Reads a Dispatch project's state at -at and its writes through the exclusive -until time.
Sets no state on the server. Writes a replay bundle, caches responses in its raw/
directory and prints JSON counts to stdout.

Bundle files under -out:
  state.json: project, at, until, issues and block_maps (when present).
  docs/<id>.md: Markdown for documents in the starting state.
  window.jsonl: One JSON event per line, as Dispatch served it.
  created-docs/<id>.md: Version 1 Markdown for documents and specs created during the window.
  roster.json: Sessions the replay acts as. Entries have session_id and source,
  and session_title, machine and cwd when set.
  bundle.meta.json: project, at, until, fetched_at, counts, created_specs and files.
  created_specs, when present, maps new issue keys to their spec IDs.
  files maps each other bundle file's path to its SHA-256 hash.

Reads DISPATCH_URL and DISPATCH_TOKEN_FILE from its own environment. Run
"$LOADTEST_ROOT/bin/loadgen" replay-fetch ... directly. stack.sh loadgen uses
env -i and does not pass these variables. See loadgen replay-pack -h for how to
pack and publish the bundle.`)
	project := fl.String("project", "", "project key, e.g. LINUX")
	atFlag := fl.String("at", "", "the state instant (RFC 3339)")
	untilFlag := fl.String("until", "", "the window's end, exclusive (RFC 3339)")
	out := fl.String("out", "", "bundle directory; its raw/ is the response cache")
	conc := fl.Int("concurrency", replayMaxConc, fmt.Sprintf("requests in flight, 1 to %d", replayMaxConc))
	keys := fl.String("keys", "", "comma-separated issue keys: a debug subset, with no placeholders")
	if err := parseCommandFlags(fl, args); err != nil {
		return err
	}
	if *project == "" || *atFlag == "" || *untilFlag == "" || *out == "" {
		return fmt.Errorf("-project, -at, -until and -out are required")
	}
	at, err := time.Parse(time.RFC3339Nano, *atFlag)
	if err != nil {
		return fmt.Errorf("-at: %w", err)
	}
	until, err := time.Parse(time.RFC3339Nano, *untilFlag)
	if err != nil {
		return fmt.Errorf("-until: %w", err)
	}
	if !until.After(at) {
		return fmt.Errorf("-until must be after -at")
	}
	if *conc < 1 || *conc > replayMaxConc {
		return fmt.Errorf("-concurrency must be 1 to %d", replayMaxConc)
	}
	base := os.Getenv("DISPATCH_URL")
	tokenFile := os.Getenv("DISPATCH_TOKEN_FILE")
	if base == "" || tokenFile == "" {
		return fmt.Errorf("DISPATCH_URL and DISPATCH_TOKEN_FILE must be set")
	}
	tok, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("read DISPATCH_TOKEN_FILE: %w", err)
	}
	var subset []string
	if *keys != "" {
		for _, k := range strings.Split(*keys, ",") {
			if k = strings.TrimSpace(k); k != "" {
				subset = append(subset, k)
			}
		}
	}
	f := &replayFetcher{
		api:  newAPI(base, strings.TrimSpace(string(tok)), *conc),
		raw:  filepath.Join(*out, bundleRawDir),
		conc: *conc,
		lg:   newLogger("replay-fetch"),
	}
	counts, err := f.run(context.Background(), *project, at.UTC(), until.UTC(), *out, subset)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(counts, "", "  ")
	fmt.Println(string(b))
	return nil
}

type replayFetcher struct {
	api  *api
	raw  string
	conc int
	lg   *log.Logger
	gets atomic.Int64
}

type httpStatusError struct {
	route  string
	status int
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("GET %s: status %d", e.route, e.status) }

var errStoredFile = errors.New("a stored file's bytes (Content-Disposition: attachment)")

func (f *replayFetcher) get(ctx context.Context, route, path string, attempts int) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		f.gets.Add(1)
		res := f.api.call(ctx, http.MethodGet, path, who{}, nil)
		if res.ok() {
			if res.attachment {
				return nil, fmt.Errorf("GET %s: %w", route, errStoredFile)
			}
			return res.body, nil
		}
		if !res.transient() || attempt >= attempts || ctx.Err() != nil {
			if res.err != nil {
				inner := res.err
				var ue *url.Error
				if errors.As(inner, &ue) {
					inner = ue.Err
				}
				return nil, fmt.Errorf("GET %s: transport error (%T) after %d attempts", route, inner, attempt)
			}
			return nil, &httpStatusError{route: route, status: res.status}
		}
		backoff := min(time.Second<<(attempt-1), 30*time.Second)
		if !sleepUntil(ctx, time.Now().Add(backoff)) {
			return nil, ctx.Err()
		}
	}
}

func (f *replayFetcher) cached(ctx context.Context, rel, route, path string) ([]byte, error) {
	return f.kept(rel, func() ([]byte, error) { return f.get(ctx, route, path, 6) })
}

func (f *replayFetcher) kept(rel string, read func() ([]byte, error)) ([]byte, error) {
	p := filepath.Join(f.raw, rel)
	if b, err := os.ReadFile(p); err == nil {
		return b, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	b, err := read()
	if err != nil {
		return nil, err
	}
	return b, writeFileAtomic(p, b)
}

func notOfV2(rel string, err error) error {
	return fmt.Errorf("%s is no answer of /api/v2 (%w): an older replay-fetch kept it, so fetch again into an empty -out directory",
		filepath.Join(bundleRawDir, rel), err)
}

func fetchList[T any](ctx context.Context, f *replayFetcher, rel, route, path string) ([]T, error) {
	body, err := f.kept(rel, func() ([]byte, error) { return f.wholeList(ctx, route, path) })
	if err != nil {
		return nil, err
	}
	list, err := decodeList[T](body)
	if err != nil {
		return nil, notOfV2(rel, err)
	}
	return list.Items, nil
}

type listedRow struct {
	Key    string `json:"key"`
	ID     string `json:"id"`
	Number int    `json:"number"`
}

func (f *replayFetcher) wholeList(ctx context.Context, route, path string) ([]byte, error) {
	for range replayListReadings {
		rows, err := f.readPages(ctx, route, path)
		if err == nil {
			return json.Marshal(listPage[json.RawMessage]{Items: rows, Total: new(len(rows))})
		}
		if !errors.Is(err, errListMoved) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("GET %s: the list kept changing through %d readings: run replay-fetch again", route, replayListReadings)
}

func (f *replayFetcher) readPages(ctx context.Context, route, path string) ([]json.RawMessage, error) {
	distinct := map[listedRow]bool{}
	total := -1
	return wholeList(func(held int) (page listPage[json.RawMessage], err error) {
		body, err := f.get(ctx, route, fmt.Sprintf("%slimit=%d&offset=%d", path, replayPageLimit, held), 6)
		if err != nil {
			return page, err
		}
		if page, err = decodeList[json.RawMessage](body); err != nil {
			return page, fmt.Errorf("GET %s: %w", route, err)
		}
		for _, raw := range page.Items {
			var row listedRow
			if err := json.Unmarshal(raw, &row); err != nil {
				return page, fmt.Errorf("GET %s: %w", route, err)
			}
			distinct[row] = true
		}
		if total < 0 {
			total = *page.Total
		}
		if *page.Total != total || len(distinct) != held+len(page.Items) {
			return page, errListMoved
		}
		return page, nil
	})
}

type issueLog struct {
	Key    string
	Number int
	Events []replayEvent
}

func (f *replayFetcher) fetchLog(ctx context.Context, key string, number int, until time.Time) (issueLog, error) {
	lg := issueLog{Key: key, Number: number}
	after := 0
	var rel string
	for page, err := range listPages(func(held int) (page listPage[json.RawMessage], err error) {
		rel = filepath.Join("events", key, strconv.Itoa(after)+".json")
		path := fmt.Sprintf("/api/v2/issues/%s/events?after=%d&limit=%d", url.PathEscape(key), after, replayPageLimit)
		body, err := f.cached(ctx, rel, "/api/v2/issues/{key}/events", path)
		if err != nil {
			return page, err
		}
		if page, err = decodeList[json.RawMessage](body); err != nil {
			return page, notOfV2(rel, err)
		}
		*page.Total = held + max(*page.Total, len(page.Items))
		return page, nil
	}) {
		if errors.Is(err, errListMoved) {
			return lg, fmt.Errorf("%s: %w", filepath.Join(bundleRawDir, rel), err)
		}
		if err != nil {
			return lg, err
		}
		for _, raw := range page {
			ev, err := parseReplayEvent(raw)
			if err != nil {
				return lg, fmt.Errorf("%s events after %d: %w", key, after, err)
			}
			lg.Events = append(lg.Events, ev)
		}
		if len(page) == 0 {
			break
		}
		last := lg.Events[len(lg.Events)-1]
		if last.Seq <= after {
			return lg, fmt.Errorf("%s: its last event is %d, and the page starts after %d", filepath.Join(bundleRawDir, rel), last.Seq, after)
		}
		if last.CreatedAt.After(until.Add(replayPageSlack)) {
			break
		}
		after = last.Seq
	}
	return lg, nil
}

type versionText struct {
	Markdown *string `json:"markdown"`
	servedVersion
}

func artifactsFile(key string) string { return filepath.Join("artifacts", key+".json") }

func versionsDir(id string) (string, error) {
	dir := filepath.Join("versions", id)
	if filepath.Dir(dir) != "versions" || filepath.Base(dir) != id {
		return "", fmt.Errorf("artifact id %q is no name for a directory", id)
	}
	return dir, nil
}

func (f *replayFetcher) artifacts(ctx context.Context, key string) ([]servedArtifact, error) {
	return fetchList[servedArtifact](ctx, f, artifactsFile(key), "/api/v2/issues/{key}/artifacts", "/api/v2/issues/"+url.PathEscape(key)+"/artifacts?")
}

func (f *replayFetcher) artifactsAt(ctx context.Context, key string, at time.Time) ([]servedArtifact, error) {
	listed, err := f.artifacts(ctx, key)
	if err != nil {
		return nil, err
	}
	held := make([]servedArtifact, 0, len(listed))
	for _, la := range listed {
		if !la.CreatedAt.Before(at) {
			continue
		}
		dir, err := versionsDir(la.ID)
		if err != nil {
			return nil, err
		}
		la.Versions, err = fetchList[servedVersion](ctx, f, filepath.Join(dir, "list.json"), "/api/v2/artifacts/{id}/versions",
			"/api/v2/artifacts/"+url.PathEscape(la.ID)+"/versions?")
		var se *httpStatusError
		if errors.As(err, &se) && (se.status == http.StatusNotFound || se.status == http.StatusGone) {
			continue
		}
		if err != nil {
			return nil, err
		}
		held = append(held, la)
	}
	return held, nil
}

func versionAt(versions []servedVersion, at time.Time) (servedVersion, bool) {
	var best servedVersion
	found := false
	for _, v := range versions {
		if v.CreatedAt.Before(at) && (!found || v.Number > best.Number) {
			best, found = v, true
		}
	}
	return best, found
}

func (f *replayFetcher) docText(ctx context.Context, id string, n int) ([]byte, bool, error) {
	dir, err := versionsDir(id)
	if err != nil {
		return nil, false, err
	}
	dir = filepath.Join(f.raw, dir)
	okPath := filepath.Join(dir, strconv.Itoa(n)+".document.json")
	badPath := filepath.Join(dir, strconv.Itoa(n)+".unreadable")
	body, err := os.ReadFile(okPath)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(badPath); err == nil {
			return nil, false, nil
		}
		body, err = f.get(ctx, "/api/v2/artifacts/{id}/versions/{n}",
			fmt.Sprintf("/api/v2/artifacts/%s/versions/%d", url.PathEscape(id), n), 3)
		var se *httpStatusError
		if errors.As(err, &se) && se.status != http.StatusUnauthorized && se.status != http.StatusForbidden {
			return nil, false, writeFileAtomic(badPath, []byte(strconv.Itoa(se.status)+"\n"))
		}
		if errors.Is(err, errStoredFile) {
			return nil, false, writeFileAtomic(badPath, []byte("attachment\n"))
		}
		if err != nil {
			return nil, false, err
		}
		if err := writeFileAtomic(okPath, body); err != nil {
			return nil, false, err
		}
	} else if err != nil {
		return nil, false, err
	}
	var v versionText
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, false, fmt.Errorf("artifact %s version %d: %w", id, n, err)
	}
	if v.Markdown == nil {
		return nil, false, nil
	}
	return []byte(*v.Markdown), true, nil
}

func (f *replayFetcher) run(ctx context.Context, project string, at, until time.Time, out string, subset []string) (replayCounts, error) {
	var counts replayCounts
	if err := os.MkdirAll(f.raw, 0o755); err != nil {
		return counts, err
	}
	listed, err := fetchList[listedRow](ctx, f, "issues.json", "/api/v2/issues", "/api/v2/issues?project="+url.QueryEscape(project)+"&sort=rank&")
	if err != nil {
		return counts, err
	}
	numbers := map[string]int{}
	for _, is := range listed {
		n, err := issueNumber(project, is.Key)
		if err != nil {
			return counts, err
		}
		numbers[is.Key] = n
	}
	keys := subset
	if keys == nil {
		for k := range numbers {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		if _, ok := numbers[k]; !ok {
			return counts, fmt.Errorf("issue %s is not in project %s's listing", k, project)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return numbers[keys[i]] < numbers[keys[j]] })
	f.lg.Printf("listing: %d issues, fetching %d logs", len(listed), len(keys))

	logs := make([]issueLog, len(keys))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(f.conc)
	for i, k := range keys {
		g.Go(func() error {
			lg, err := f.fetchLog(gctx, k, numbers[k], until)
			logs[i] = lg
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return counts, err
	}
	rec, err := buildState(project, at, until, logs, subset != nil)
	if err != nil {
		return counts, err
	}
	f.lg.Printf("logs: %d issues at at, %d window events", countExisting(rec.State.Issues), len(rec.Window))

	listings := make(map[string][]servedArtifact)
	var existing []string
	for _, is := range rec.State.Issues {
		if is.Exists {
			existing = append(existing, is.Key)
		}
	}
	listingsByIdx := make([][]servedArtifact, len(existing))
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(f.conc)
	for i, k := range existing {
		g.Go(func() error {
			listing, err := f.artifactsAt(gctx, k, at)
			listingsByIdx[i] = listing
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return counts, err
	}
	for i, k := range existing {
		listings[k] = listingsByIdx[i]
	}
	unlisted := attachArtifacts(&rec.State, listings, rec.CreatedBefore, at)
	byID := map[string]servedArtifact{}
	for _, ls := range listings {
		for _, la := range ls {
			byID[la.ID] = la
		}
	}
	setBlockVersions(&rec.State, byID)

	for _, d := range []string{bundleDocsDir, bundleCreatedDir} {
		if err := os.RemoveAll(filepath.Join(out, d)); err != nil {
			return counts, err
		}
		if err := os.MkdirAll(filepath.Join(out, d), 0o755); err != nil {
			return counts, err
		}
	}
	var docs []*replayArtifact
	for i := range rec.State.Issues {
		for j := range rec.State.Issues[i].Artifacts {
			if a := &rec.State.Issues[i].Artifacts[j]; a.Kind == "doc" {
				docs = append(docs, a)
			}
		}
	}
	docBytes := make([]int, len(docs))
	texts := make([]string, len(docs))
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(f.conc)
	for i, a := range docs {
		g.Go(func() error {
			for n := a.Version; n >= 1; n-- {
				text, ok, err := f.docText(gctx, a.ID, n)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				rel := bundleDocsDir + "/" + a.ID + ".md"
				if err := os.WriteFile(filepath.Join(out, filepath.FromSlash(rel)), text, 0o644); err != nil {
					return err
				}
				a.TextPath, a.TextVersion, docBytes[i], texts[i] = rel, n, len(text), string(text)
				return nil
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return counts, err
	}
	f.lg.Printf("docs: %d texts", len(docs))

	created := createdDocIDs(rec.Window)
	specs, err := f.createdSpecs(ctx, rec.Window)
	if err != nil {
		return counts, err
	}
	fetchIDs := slices.Clone(created)
	seenID := map[string]bool{}
	for _, id := range created {
		seenID[id] = true
	}
	for _, s := range specs {
		if s.ID != "" && !seenID[s.ID] {
			seenID[s.ID] = true
			fetchIDs = append(fetchIDs, s.ID)
		}
	}
	fetchedOK := make([]bool, len(fetchIDs))
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(f.conc)
	for i, id := range fetchIDs {
		g.Go(func() error {
			text, ok, err := f.docText(gctx, id, 1)
			if err != nil || !ok {
				return err
			}
			fetchedOK[i] = true
			return os.WriteFile(filepath.Join(out, bundleCreatedDir, id+".md"), text, 0o644)
		})
	}
	if err := g.Wait(); err != nil {
		return counts, err
	}
	readable := map[string]bool{}
	for i, id := range fetchIDs {
		readable[id] = fetchedOK[i]
	}
	createdSpecs := map[string]string{}
	for _, s := range specs {
		if readable[s.ID] {
			createdSpecs[s.Key] = s.ID
		}
	}
	f.lg.Printf("created: %d documents, %d specs", len(created), len(specs))

	docTexts := map[string]string{}
	for i, a := range docs {
		if a.TextPath != "" {
			docTexts[a.ID] = texts[i]
		}
	}
	dropResolvedOutsideText(&rec.State, docTexts)
	mapsUnavailable, err := f.fetchBlockMaps(ctx, &rec.State, rec.Window, docTexts)
	if err != nil {
		return counts, err
	}
	f.lg.Printf("block maps: %d read, %d unavailable", len(rec.State.BlockMaps), mapsUnavailable)

	roster := buildRoster(rec.State, rec.Window, rec.Origins)
	counts = stateCounts(rec.State, rec.Window)
	counts.ArtifactsUnlisted = unlisted
	counts.Roster = len(roster)
	for i, a := range docs {
		counts.DocBytes += docBytes[i]
		switch {
		case a.TextVersion == 0:
			counts.DocsUnreadable++
		case a.TextVersion < a.Version:
			counts.DocsFellBack++
		}
	}
	for _, id := range created {
		if readable[id] {
			counts.CreatedDocs++
		} else {
			counts.CreatedDocsUnreadable++
		}
	}
	counts.CreatedSpecs = len(createdSpecs)
	counts.CreatedSpecsUnreadable = len(specs) - len(createdSpecs)
	counts.VersionSizesMissing = versionSizesMissing(docs)
	counts.BlockMaps, counts.BlockMapsUnavailable = len(rec.State.BlockMaps), mapsUnavailable
	counts.AnchorRules = countAnchorRules(rec.State, rec.Window, docTexts)
	f.lg.Printf("requests: %d GETs sent this run", f.gets.Load())

	stateJSON, err := json.MarshalIndent(rec.State, "", "  ")
	if err != nil {
		return counts, err
	}
	rosterJSON, err := json.MarshalIndent(roster, "", "  ")
	if err != nil {
		return counts, err
	}
	var window bytes.Buffer
	for _, ev := range rec.Window {
		window.Write(ev.Raw)
		window.WriteByte('\n')
	}
	for name, data := range map[string][]byte{
		bundleStateFile:  append(stateJSON, '\n'),
		bundleRosterFile: append(rosterJSON, '\n'),
		bundleWindowFile: window.Bytes(),
	} {
		if err := writeFileAtomic(filepath.Join(out, name), data); err != nil {
			return counts, err
		}
	}
	files, err := hashBundleFiles(out)
	if err != nil {
		return counts, err
	}
	meta := replayMeta{Project: project, At: at, Until: until, FetchedAt: time.Now().UTC(), Counts: counts,
		CreatedSpecs: createdSpecs, Files: files}
	metaJSON, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return counts, err
	}
	return counts, writeFileAtomic(filepath.Join(out, bundleMetaFile), append(metaJSON, '\n'))
}

func issueNumber(project, key string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(key, project+"-"))
	if err != nil || !strings.HasPrefix(key, project+"-") || !text.IsIssueKey(key) {
		return 0, fmt.Errorf("issue key %q is not %s-<number>", key, project)
	}
	return n, nil
}

func hashBundleFiles(dir string) (map[string]string, error) {
	files := map[string]string{}
	err := walkBundle(dir, func(rel, abs string) error {
		if rel == bundleMetaFile {
			return nil
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return err
		}
		files[rel] = sha256Hex(b)
		return nil
	})
	return files, err
}

func walkBundle(dir string, fn func(rel, abs string) error) error {
	var rels []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == bundleRawDir {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			rels = append(rels, rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := fn(rel, filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
