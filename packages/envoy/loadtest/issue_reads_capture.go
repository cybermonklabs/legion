package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// loadgen issue-reads-capture-writes reads production's answers for the writes the SQL seed
// cannot make, with the pod's own Dispatch credential (DISPATCH_URL, DISPATCH_TOKEN_FILE, as
// replay-fetch reads them) and at most -rate reads a second, and records of them only sizes,
// structures, counts and placeholders (writes.json, the contract of the run's tools): for each
// document an artifact line of the census targets, and each document production's v2 issue and
// project lists name in a form of skeletons.json's that reads the text of each document it lists
// (include=text), its text read (production's live text: its size and block structure, which
// version it is, newest, an older one by its distance from the newest, or none, from the answer's
// unsettled and version, and the state of each ask block's ask) and its newest version's own text;
// each other Markdown version a line targets, its structure; each JSON file version a line
// targets, the gzip size of its bytes; each version a version route of the workload targets that
// the census holds no read of (captureUnreadVersions), a Markdown one's size and structure and a
// file's size, media type and gzip size, and its own facts (its authors' signature, whether it
// has a summary and a name, its mime column); the own facts of each version production's v2
// version list of an artifact lists, of each target of skeletons.json's and the workload's
// (captureListedVersions); each coverage target's GET /api/v1/issues/{key}/coverage, each
// requirement's text by its size, and each steps target's GET /api/v1/issues/{key}/steps. The
// coverage and steps targets are the issues the workload's coverage and steps variants weigh
// (-workload), or every issue of the census where no workload is given, which then names no
// version target either. No production text, slug, name, session id or caller enters the file;
// the map from each production name to its placeholder (-map, the one issue-reads-shapes writes)
// gives every placeholder, an artifact the shapes make of an issue line's counts by the production
// id its entry of the line's facts names among them (knowMadeArtifacts).

// captureRun is one capture: production's client, the pace, the placeholders and what it found.
type captureRun struct {
	base, token string
	client      *http.Client
	pace        *time.Ticker
	ph          *placeholders
	reads       int
	skipped     map[string]int
}

// get reads path from production at the run's pace and answers its status, its header and its
// body. A transport error names its operation and cause and never the URL, which holds
// production's names (url.Error's message does).
func (c *captureRun) get(ctx context.Context, path string) (int, http.Header, []byte, error) {
	<-c.pace.C
	c.reads++
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "loadgen-issue-reads/capture-writes")
	resp, err := c.client.Do(req)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			return 0, nil, nil, fmt.Errorf("%s: %w", failed.Op, failed.Err)
		}
		return 0, nil, nil, errors.New("the read failed")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body, err
}

// getJSON reads path and decodes its 200 answer into v; any other status is the capture's
// failure, naming the path's placeholder target and never the path.
func (c *captureRun) getJSON(ctx context.Context, path, target string, v any) error {
	status, _, body, err := c.get(ctx, path)
	if err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("read %s: production answers %d", target, status)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("read %s: %w", target, err)
	}
	return nil
}

// runIssueReadsCaptureWrites is loadgen issue-reads-capture-writes.
func runIssueReadsCaptureWrites(args []string) error {
	fs := flag.NewFlagSet("issue-reads-capture-writes", flag.ExitOnError)
	var census fileList
	fs.Var(&census, "census", "a census file (census.sh's JSON lines); give it once for each")
	mapFile := fs.String("map", "", "map.json: each production name and its placeholder (issue-reads-shapes' -map-out)")
	skeletons := fs.String("skeletons", "", "skeletons.json (loadgen issue-reads-skeleton capture): the v2 issue and project lists it reads with include=text, each document of which is a text target")
	out := fs.String("out", "", "writes.json")
	workloadFile := fs.String("workload", "", "the workload file whose coverage and steps variants name the coverage and steps targets (default: every issue of the census), and whose version routes name the versions read beside the census's")
	rate := fs.Float64("rate", 5, "production reads a second at most")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if len(census) == 0 || *mapFile == "" || *skeletons == "" || *out == "" {
		return errors.New("-census, -map, -skeletons and -out are required")
	}
	if *rate <= 0 || *rate > 5 {
		return errors.New("-rate is at most 5 reads a second, the pace production's capture keeps")
	}
	base, tokenFile := os.Getenv("DISPATCH_URL"), os.Getenv("DISPATCH_TOKEN_FILE")
	if base == "" || tokenFile == "" {
		return errors.New("DISPATCH_URL and DISPATCH_TOKEN_FILE must be set: the pod's own Dispatch credential")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("read DISPATCH_TOKEN_FILE: %w", err)
	}
	read, placeholderCensus, err := readShapesCensus(census)
	if err != nil {
		return err
	}
	if _, err := os.Stat(*mapFile); err != nil {
		return fmt.Errorf("-map: %w", err)
	}
	ph, err := readPlaceholders(*mapFile, placeholderCensus)
	if err != nil {
		return err
	}
	made := read.knowMadeArtifacts(ph)
	var workload *issueReadsWorkload
	if *workloadFile != "" {
		workload = &issueReadsWorkload{}
		if err := readJSONFile(*workloadFile, workload); err != nil {
			return err
		}
	}
	coverage, steps, err := captureIssueTargets(read, ph, workload)
	if err != nil {
		return err
	}
	var skeletonsRead skeletonsFile
	if err := readJSONFile(*skeletons, &skeletonsRead); err != nil {
		return err
	}
	c := &captureRun{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(string(token)),
		client: &http.Client{Timeout: 120 * time.Second}, pace: time.NewTicker(time.Duration(float64(time.Second) / *rate)),
		ph: ph, skipped: map[string]int{}}
	defer c.pace.Stop()
	ctx := context.Background()
	writes := writesFile{Documents: []writesDocument{}, Coverage: []writesCoverage{}, Steps: []writesSteps{}}
	started := time.Now()
	if err := c.captureArtifacts(ctx, read, &writes); err != nil {
		return err
	}
	names := newCaptureNames(ph, read)
	listed, err := c.captureListedDocuments(ctx, read, names, listTextReads(skeletonsRead), &writes)
	if err != nil {
		return err
	}
	if err := c.captureCoverage(ctx, coverage, &writes); err != nil {
		return err
	}
	unread := 0
	var variants []workloadVariant
	if workload != nil {
		variants = workload.Variants
		// After the text targets and the coverage targets, whose newest versions the writes upload.
		if unread, err = c.captureUnreadVersions(ctx, names, variants, &writes); err != nil {
			return err
		}
	}
	versions, err := c.captureListedVersions(ctx, names, skeletonsRead.Entries, variants, &writes)
	if err != nil {
		return err
	}
	if err := c.captureSteps(ctx, steps, &writes); err != nil {
		return err
	}
	if err := writeJSONOut(*out, writes, false); err != nil {
		return err
	}
	fmt.Printf("issue-reads-capture-writes: %d production reads in %s: %d text targets (%d of them listed by a v2 list's include=text form alone), %d served Markdown versions, %d files, %d of those versions and files the workload's version routes target and the census never read, %d versions' own facts of production's version lists, %d coverage and %d steps targets; %d artifacts the shapes make of an issue's counts resolved by their production id\n",
		c.reads, time.Since(started).Round(time.Second), len(writes.Documents), listed, len(writes.Versions), len(writes.Files), unread, versions, len(writes.Coverage), len(writes.Steps), made)
	for _, why := range slices.Sorted(maps.Keys(c.skipped)) {
		fmt.Printf("issue-reads-capture-writes: left out %d: %s\n", c.skipped[why], why)
	}
	return nil
}

// captureIssueTargets is the production keys of the coverage and the steps targets: the issues
// the workload's v1-issue-coverage and v1-issue-steps variants weigh, through the map back to
// production's keys, or every issue of the census where no workload is given (w nil).
func captureIssueTargets(census *shapesCensus, ph *placeholders, w *issueReadsWorkload) (coverage, steps []string, err error) {
	if w == nil {
		for _, line := range census.issues {
			coverage, steps = append(coverage, line.Key), append(steps, line.Key)
		}
		return coverage, steps, nil
	}
	production := map[string]string{}
	for key, placeholder := range ph.Issues {
		production[placeholder] = key
	}
	for _, v := range w.Variants {
		var into *[]string
		switch v.Name {
		case "v1-issue-coverage":
			into = &coverage
		case "v1-issue-steps":
			into = &steps
		default:
			continue
		}
		for _, weight := range v.Weights {
			key, ok := production[weight.Target.Issue]
			if !ok {
				return nil, nil, fmt.Errorf("the workload's %s weighs %s, which the map names no production issue for", v.Name, weight.Target.Issue)
			}
			*into = append(*into, key)
		}
	}
	return coverage, steps, nil
}

// placeholderOf is the artifact's placeholder name and its owner's as the map holds them.
func (c *captureRun) placeholderOf(known *knownArtifact) (artifact, ownerKind, owner string, ok bool) {
	ph, held := c.ph.Artifacts[known.row.ID]
	if !held {
		return "", "", "", false
	}
	switch known.row.OwnerKind {
	case "issue":
		owner, ok = c.ph.Issues[known.row.Owner]
	case "project":
		owner, ok = c.ph.Projects[known.row.Owner]
	case "session":
		owner, ok = c.ph.Sessions[known.row.Owner]
	}
	return ph.Name, known.row.OwnerKind, owner, ok
}

// captureArtifacts reads each artifact a line of the census targets: a document's text and its
// newest version's text, each other Markdown version a line serves, and each served JSON file
// version's bytes.
func (c *captureRun) captureArtifacts(ctx context.Context, census *shapesCensus, writes *writesFile) error {
	for _, id := range census.order {
		known := census.artifacts[id]
		served := []seedRead{}
		for _, number := range slices.Sorted(maps.Keys(known.reads)) {
			if r := known.reads[number]; r.Served {
				served = append(served, r)
			}
		}
		if len(served) == 0 {
			continue
		}
		name, ownerKind, owner, ok := c.placeholderOf(known)
		if !ok {
			return fmt.Errorf("the map holds no placeholder of an artifact the census targets: run issue-reads-shapes with this census and -map-out first")
		}
		versions := "/api/v1/artifacts/" + url.PathEscape(id) + "/versions/"
		newest := known.newest()
		textTarget := known.row.Kind == "doc" && known.reads[newest].Representation == "markdown"
		if textTarget {
			document, err := c.captureDocument(ctx, id, name, ownerKind, owner, newest)
			if err != nil {
				return err
			}
			writes.Documents = append(writes.Documents, document)
		}
		for _, r := range served {
			switch {
			case r.Representation == "markdown" && (!textTarget || r.Number != newest):
				var version struct {
					Markdown string `json:"markdown"`
				}
				if err := c.getJSON(ctx, versions+strconv.Itoa(r.Number), name, &version); err != nil {
					return err
				}
				blocks, err := documentStructure(version.Markdown)
				if err != nil {
					c.skipped["a served Markdown version whose structure does not parse"]++
					continue
				}
				writes.Versions = append(writes.Versions, writesVersion{Artifact: name, OwnerKind: ownerKind, Owner: owner,
					Number: r.Number, Bytes: len(version.Markdown), Blocks: blocks})
			case r.Representation == "bytes" && jsonMediaType(r.Mime):
				status, _, body, err := c.get(ctx, versions+strconv.Itoa(r.Number)+"?download=true")
				if err != nil || status != http.StatusOK {
					return fmt.Errorf("download version %d of %s: %d %v", r.Number, name, status, err)
				}
				writes.Files = append(writes.Files, writesFileVersion{Artifact: name, OwnerKind: ownerKind, Owner: owner,
					Number: r.Number, Bytes: int64(len(body)), Mime: r.Mime, GzipBytes: gzipLength(body)})
			}
		}
	}
	return nil
}

// newest is the number of the artifact's newest version, the one the shapes take (the shapes
// builder's knownArtifact): the census row's newest, raised to its version count and to the
// highest version a line reads, which a second census read later can hold past the first's row.
func (known *knownArtifact) newest() int {
	newest := max(known.row.Newest, known.row.Versions)
	for number := range known.reads {
		newest = max(newest, number)
	}
	return newest
}

// versionRoute says a workload variant reads one version of an artifact: a version route
// (…/versions/{number}) whose answer is the version (200), not a recorded miss, which reads none.
func versionRoute(v workloadVariant) bool {
	return strings.HasSuffix(v.Route, "/versions/{number}") && v.ExpectedStatus == http.StatusOK &&
		(v.TargetKind == targetOwnerRef || v.TargetKind == targetArtifact)
}

// captureUnreadVersions reads, through production's API, each version a version route of the
// workload targets (versionRoute) that the census holds no read of, once each: the census's
// targets were built before the workload's newest-window rates, so the seed would write such a
// version as filler of the mean size where production serves its own. Each target resolves to its
// artifact through the map and the census as the capture's other targets do (captureNames), and
// each version read is recorded as writes.json records a served version: a Markdown version in
// versions, its size and its block structure; a version stored as bytes in files, its size, its
// media type and, a JSON one's, its gzip size. Each also records its own facts (facts: its
// authors' signature, whether it has a summary and a name, its mime column), which the census never
// read: a Markdown version's JSON answer holds them, and a file's, a download, takes them from its
// artifact's v1 read, once for each artifact (versionsFacts). A version production serves as a
// file is told by its Content-Disposition, never by its content type (downloadAnswer,
// dispatch://INFRA-7290/artifact/facts-contract-md §7). issue-reads-shapes -text-targets makes each
// a served read of its artifact with those facts its own (markTextTargets), so the seed writes it
// at its size with them and the writes give a Markdown one its structure (writeVersions). A target
// that resolves to no artifact of the census, a version production answers 404 (gone), and a
// version at or past the newest version the writes upload (a text target's, writes.json's
// documents, and a coverage target's spec, the primary document of an issue whose coverage holds
// requirements), of which the seed writes no row, are counted and left out, as is the facts of a
// file version its artifact's v1 read does not list. It answers how many versions it recorded.
func (c *captureRun) captureUnreadVersions(ctx context.Context, names *captureNames, variants []workloadVariant, writes *writesFile) (int, error) {
	uploaded := map[artifactRef]int{}
	for _, d := range writes.Documents {
		if d.uploadsNewest() {
			uploaded[artifactRef{d.OwnerKind, d.Owner, d.Artifact}] = d.Newest.Number
		}
	}
	specs := map[string]bool{}
	for _, cov := range writes.Coverage {
		if len(cov.Requirements) > 0 {
			specs[cov.Issue] = true
		}
	}
	type version struct {
		id     string
		number int
	}
	seen := map[version]bool{}
	// listed is each version's own facts by number of each artifact whose v1 read the capture read.
	listed := map[string]map[int]writesVersionFacts{}
	captured := 0
	for _, v := range variants {
		if !versionRoute(v) {
			continue
		}
		for _, w := range v.Weights {
			t := w.Target
			// An owner's document by its reference, or an artifact by its placeholder (captureNames.path).
			ref := t.Artifact
			if v.TargetKind == targetOwnerRef {
				ref = t.Ref
			}
			known := names.artifacts[ref]
			if known == nil || t.Number < 1 {
				c.skipped["a version a version route of the workload targets that resolves to no artifact of the census"]++
				continue
			}
			at := version{known.row.ID, t.Number}
			if _, read := known.reads[t.Number]; read || seen[at] {
				continue
			}
			seen[at] = true
			name, ownerKind, owner, ok := c.placeholderOf(known)
			if !ok {
				return captured, fmt.Errorf("the map holds no placeholder of an artifact the workload's %s targets: run issue-reads-shapes with this census and -map-out first", v.Name)
			}
			newest, uploads := uploaded[artifactRef{ownerKind, owner, name}]
			if !uploads && known.row.Kind == "doc" && ownerKind == "issue" && known.row.Primary && specs[owner] {
				newest, uploads = known.newest(), true
			}
			if uploads && t.Number >= newest {
				c.skipped["a version a version route of the workload targets at or past the newest version the writes upload (a text target's or a coverage target's spec's)"]++
				continue
			}
			status, header, body, err := c.get(ctx, "/api/v1/artifacts/"+url.PathEscape(known.row.ID)+"/versions/"+strconv.Itoa(t.Number))
			switch {
			case err != nil:
				return captured, fmt.Errorf("read version %d of %s: %w", t.Number, name, err)
			case status == http.StatusNotFound:
				c.skipped["a version a version route of the workload targets that production answers 404 (gone)"]++
				continue
			case status != http.StatusOK:
				return captured, fmt.Errorf("read version %d of %s: production answers %d", t.Number, name, status)
			}
			if known.row.Kind == "doc" && !downloadAnswer(header) {
				var text struct {
					Markdown string `json:"markdown"`
					productionVersion
				}
				if err := json.Unmarshal(body, &text); err != nil {
					return captured, fmt.Errorf("read version %d of %s: %w", t.Number, name, err)
				}
				blocks, err := documentStructure(text.Markdown)
				if err != nil {
					c.skipped["a served Markdown version whose structure does not parse"]++
					continue
				}
				facts := text.facts()
				writes.Versions = append(writes.Versions, writesVersion{Artifact: name, OwnerKind: ownerKind, Owner: owner,
					Number: t.Number, Bytes: len(text.Markdown), Blocks: blocks, Facts: &facts})
			} else {
				// serveFileVersion's type: the row's mime, application/octet-stream where it holds none.
				file := writesFileVersion{Artifact: name, OwnerKind: ownerKind, Owner: owner, Number: t.Number,
					Bytes: int64(len(body)), Mime: cmp.Or(header.Get("Content-Type"), "application/octet-stream")}
				if jsonMediaType(file.Mime) {
					file.GzipBytes = gzipLength(body)
				}
				// A download holds no facts of its version: its artifact's v1 read lists them.
				byNumber, held := listed[known.row.ID]
				if !held {
					if byNumber, err = c.versionsFacts(ctx, known.row.ID, name); err != nil {
						return captured, err
					}
					listed[known.row.ID] = byNumber
				}
				if facts, ok := byNumber[t.Number]; ok {
					file.Facts = &facts
				} else {
					c.skipped["a version served as a file that its artifact's v1 read lists no facts of (left to its artifact's groups)"]++
				}
				writes.Files = append(writes.Files, file)
			}
			captured++
		}
	}
	return captured, nil
}

// productionVersion is what production's answer of one version (model.Version, which a Markdown
// version's JSON answer holds beside its markdown), or an item of a list of versions, gives of the
// version's own facts: its number, its authors, its summary, its name and its mime column (absent
// where it is null).
type productionVersion struct {
	Number  int             `json:"number"`
	Authors json.RawMessage `json:"authors"`
	Summary *string         `json:"summary"`
	Named   bool            `json:"named"`
	Mime    *string         `json:"mime"`
}

// facts is v's own facts as writes.json records them (the facts contract,
// dispatch://INFRA-7290/artifact/facts-contract-md §3, version_reads): each author's signature
// (actorSignature), never the author, null where its authors is no array; whether it has a
// summary, whether it is named, and its stored mime.
func (v productionVersion) facts() writesVersionFacts {
	f := writesVersionFacts{Summary: v.Summary != nil, Named: v.Named, StoredMime: v.Mime}
	var authors any
	if json.Unmarshal(v.Authors, &authors) == nil {
		if list, ok := authors.([]any); ok {
			f.Authors = make(authorsSignature, len(list))
			for i, author := range list {
				f.Authors[i] = actorSignature(author)
			}
		}
	}
	return f
}

// versionsFacts is each version's own facts the artifact's v1 read lists (its versions, which hold
// no markdown), by number.
func (c *captureRun) versionsFacts(ctx context.Context, id, name string) (map[int]writesVersionFacts, error) {
	var artifact struct {
		Versions []productionVersion `json:"versions"`
	}
	if err := c.getJSON(ctx, "/api/v1/artifacts/"+url.PathEscape(id), name, &artifact); err != nil {
		return nil, err
	}
	byNumber := make(map[int]writesVersionFacts, len(artifact.Versions))
	for _, v := range artifact.Versions {
		byNumber[v.Number] = v.facts()
	}
	return byNumber, nil
}

// versionListVariant is the v2 list of an artifact's versions, which answers a page of them, each
// with its own facts and no markdown.
const versionListVariant = "v2-artifact-versions"

// captureListedVersions reads production's v2 version list of each target of versionListVariant,
// skeletons.json's entries of it and the weights of the workload's (where it is given, and names
// more), in each form skeletons.json's entries of the variant read it in (each entry's own in the
// form production answered it, production_query, else query; the plain form where no entry names
// one), once each, and records, for each version a list lists, its own facts (listed_versions:
// its authors' signature, whether it has a summary and a name, and its mime column). The census
// gives an artifact's facts as counts over all its versions, so which versions of a page hold a
// summary or which authors the dealing rule would guess; the shapes make these the versions' own
// facts (takeListedFacts), so the seed writes them. A target that resolves to no artifact of the
// census, and a list production answers 404 (gone), are counted and left out. It answers how many
// versions it recorded.
func (c *captureRun) captureListedVersions(ctx context.Context, names *captureNames, entries []skeletonEntry, variants []workloadVariant, writes *writesFile) (int, error) {
	type read struct {
		v      workloadVariant
		target readTarget
		form   string
	}
	var reads []read
	forms := []string{}
	for _, e := range entries {
		if e.Variant != versionListVariant {
			continue
		}
		form := cmp.Or(e.ProductionQuery, e.Query)
		reads = append(reads, read{workloadVariant{Name: e.Variant, Route: e.Route, Path: e.Path, TargetKind: e.TargetKind}, e.Target, form})
		if !slices.Contains(forms, form) {
			forms = append(forms, form)
		}
	}
	if len(forms) == 0 {
		forms = append(forms, "")
	}
	for _, v := range variants {
		if v.Name != versionListVariant {
			continue
		}
		for _, w := range v.Weights {
			for _, form := range forms {
				reads = append(reads, read{v, w.Target, form})
			}
		}
	}
	type version struct {
		ref    artifactRef
		number int
	}
	done, seen := map[string]bool{}, map[version]bool{}
	recorded := 0
	for _, r := range reads {
		known := names.artifacts[r.target.Artifact]
		if known == nil {
			c.skipped["a version list target that resolves to no artifact of the census"]++
			continue
		}
		key := known.row.ID + "\x00" + r.form
		if done[key] {
			continue
		}
		done[key] = true
		name, ownerKind, owner, ok := c.placeholderOf(known)
		if !ok {
			return recorded, fmt.Errorf("the map holds no placeholder of an artifact %s targets: run issue-reads-shapes with this census and -map-out first", r.v.Name)
		}
		path, _, err := names.path(r.v, r.target)
		if err != nil {
			return recorded, fmt.Errorf("%s %s: %w", r.v.Name, name, err)
		}
		if r.form != "" {
			path += "?" + r.form
		}
		status, _, body, err := c.get(ctx, path)
		switch {
		case err != nil:
			return recorded, fmt.Errorf("read the versions of %s: %w", name, err)
		case status == http.StatusNotFound:
			c.skipped["a version list production answers 404 (gone)"]++
			continue
		case status != http.StatusOK:
			return recorded, fmt.Errorf("read the versions of %s: production answers %d", name, status)
		}
		var list struct {
			Items []productionVersion `json:"items"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return recorded, fmt.Errorf("read the versions of %s: %w", name, err)
		}
		ref := artifactRef{ownerKind, owner, name}
		for _, item := range list.Items {
			if seen[version{ref, item.Number}] {
				continue
			}
			seen[version{ref, item.Number}] = true
			writes.Listed = append(writes.Listed, writesListedVersion{Artifact: name, OwnerKind: ownerKind, Owner: owner,
				Number: item.Number, Facts: item.facts()})
			recorded++
		}
	}
	return recorded, nil
}

// textListVariants are the v2 lists of an issue's and of a project's artifacts, whose form with
// include=text answers the text of each document it lists.
var textListVariants = map[string]bool{"v2-issue-artifacts": true, "v2-project-artifacts": true}

// listTextReads are skeletons.json's entries of the v2 lists (textListVariants) read in a form
// that reads the text of each document it lists (readsListedText), one for each target and form:
// the lists whose documents the stack's answers hold the text of only where they are text targets.
func listTextReads(file skeletonsFile) []skeletonEntry {
	seen := map[string]bool{}
	var reads []skeletonEntry
	for _, e := range file.Entries {
		key := e.Variant + "\x00" + targetText(e.Target) + "\x00" + e.Query
		if !textListVariants[e.Variant] || !readsListedText(e.Query) || seen[key] {
			continue
		}
		seen[key] = true
		reads = append(reads, e)
	}
	return reads
}

// readsListedText says a list's query reads the text of each item it lists: an include of text,
// alone or among others (include=text,blocks).
func readsListedText(query string) bool {
	values, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	for _, include := range values["include"] {
		if slices.Contains(strings.Split(include, ","), "text") {
			return true
		}
	}
	return false
}

// captureListedDocuments reads production's list of each of reads in its form (the form
// production answered skeletons.json's entry in, its production_query, else its query), and
// captures as a text target each document the list names that writes holds no text target of
// yet, as captureArtifacts captures one (captureDocument: its newest version's structure and its
// live text), its production id resolved to its placeholder through the map: a document the shapes
// make of its issue's counts by the id its entry of the issue line's facts names
// (knowMadeArtifacts), as a known one. A listed document neither the census nor the map knows, and
// one whose newest version the census read as bytes, is counted and left out. It answers how many
// documents it captured.
func (c *captureRun) captureListedDocuments(ctx context.Context, census *shapesCensus, names *captureNames, reads []skeletonEntry, writes *writesFile) (int, error) {
	held := make(map[artifactRef]bool, len(writes.Documents))
	for _, d := range writes.Documents {
		held[artifactRef{d.OwnerKind, d.Owner, d.Artifact}] = true
	}
	captured := 0
	for _, e := range reads {
		target := e.Variant + " " + targetText(e.Target)
		path, _, err := names.path(workloadVariant{Name: e.Variant, Route: e.Route, Path: e.Path, TargetKind: e.TargetKind}, e.Target)
		if err != nil {
			return captured, fmt.Errorf("%s: %w", target, err)
		}
		var list struct {
			Items []struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			} `json:"items"`
		}
		if err := c.getJSON(ctx, path+"?"+cmp.Or(e.ProductionQuery, e.Query), target, &list); err != nil {
			return captured, err
		}
		for _, item := range list.Items {
			if item.Kind != "doc" {
				continue
			}
			known := census.artifacts[item.ID]
			if known == nil {
				c.skipped["a document a v2 list's include=text form names that the census does not know"]++
				continue
			}
			name, ownerKind, owner, ok := c.placeholderOf(known)
			if !ok {
				return captured, fmt.Errorf("the map holds no placeholder of a document %s lists: run issue-reads-shapes with this census and -map-out first", target)
			}
			ref := artifactRef{ownerKind, owner, name}
			if held[ref] {
				continue
			}
			held[ref] = true
			newest := known.newest()
			if r, read := known.reads[newest]; known.row.Kind != "doc" || read && r.Representation != "markdown" {
				c.skipped["a document a v2 list's include=text form names whose newest version is no Markdown"]++
				continue
			}
			document, err := c.captureDocument(ctx, item.ID, name, ownerKind, owner, newest)
			if err != nil {
				return captured, err
			}
			writes.Documents = append(writes.Documents, document)
			captured++
		}
	}
	return captured, nil
}

// captureDocument reads one text target: its newest version's text, of the number the census
// gives, and its text read, whose unsettled and version say which version the live text is, and
// whose asks member, one entry for each ask block in document order, gives each ask block's state,
// how many options its answer selected, and whether it has an answer's words and an answerer, and
// never the words or the answerer (dispatch://INFRA-7290/artifact/facts-contract-md §6). A text
// read that answers a version past the census's newest marks the document moved: production wrote
// it after the census, the seed holds the census's versions, and the read-back lists its reads'
// differences apart (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394).
func (c *captureRun) captureDocument(ctx context.Context, id, name, ownerKind, owner string, newest int) (writesDocument, error) {
	document := writesDocument{Artifact: name, OwnerKind: ownerKind, Owner: owner}
	var version struct {
		Markdown string `json:"markdown"`
	}
	if err := c.getJSON(ctx, "/api/v1/artifacts/"+url.PathEscape(id)+"/versions/"+strconv.Itoa(newest), name, &version); err != nil {
		return document, err
	}
	blocks, err := documentStructure(version.Markdown)
	if err != nil {
		return document, fmt.Errorf("the structure of %s's newest version: %w", name, err)
	}
	document.Newest = writesText{Number: newest, Bytes: len(version.Markdown), Blocks: blocks}
	var text struct {
		Markdown  string `json:"markdown"`
		Unsettled bool   `json:"unsettled"`
		Version   *int   `json:"version"`
		Asks      []struct {
			State      string   `json:"state"`
			AnsweredBy *string  `json:"answered_by"`
			Selected   []string `json:"selected"`
			Answer     *string  `json:"answer"`
		} `json:"asks"`
	}
	if err := c.getJSON(ctx, "/api/v1/artifacts/"+url.PathEscape(id)+"/text", name, &text); err != nil {
		return document, err
	}
	document.Asks = make([]writesAsk, 0, len(text.Asks))
	for _, ask := range text.Asks {
		document.Asks = append(document.Asks, writesAsk{State: ask.State, Selected: len(ask.Selected),
			Answer: ask.Answer != nil, AnsweredBy: ask.AnsweredBy != nil})
	}
	switch {
	case text.Unsettled || text.Version == nil:
		document.Live = writesLive{Matches: "none"}
	case *text.Version >= newest:
		document.Live = writesLive{Matches: "newest"}
		if *text.Version > newest {
			document.Moved = true
			c.skipped["a text target production wrote a version past the census's newest of (taken as its newest, marked moved)"]++
		}
		return document, nil
	default:
		document.Live = writesLive{Matches: "older", Distance: newest - *text.Version}
	}
	live, err := documentStructure(text.Markdown)
	if err != nil {
		return document, fmt.Errorf("the structure of %s's live text: %w", name, err)
	}
	document.Live.Bytes, document.Live.Blocks = len(text.Markdown), live
	return document, nil
}

// jsonMediaType says mime is a JSON media type, which the server gzips (compressibleAnswer).
func jsonMediaType(mime string) bool {
	base, _, _ := strings.Cut(strings.ToLower(mime), ";")
	base = strings.TrimSpace(base)
	return base == "application/json" || strings.HasSuffix(base, "+json")
}

// captureCoverage reads each coverage target's coverage: whether it has a plan, and each
// requirement's counts of what serves it and the byte length of its text, never the text
// (dispatch://INFRA-7290/artifact/facts-contract-md §6).
func (c *captureRun) captureCoverage(ctx context.Context, keys []string, writes *writesFile) error {
	for _, key := range keys {
		placeholder, ok := c.ph.Issues[key]
		if !ok {
			return fmt.Errorf("the map holds no placeholder of a coverage target")
		}
		var coverage struct {
			HasPlan      bool `json:"has_plan"`
			Requirements []struct {
				Text      string `json:"text"`
				Checks    int    `json:"checks"`
				PlanTasks int    `json:"plan_tasks"`
			} `json:"requirements"`
		}
		if err := c.getJSON(ctx, "/api/v1/issues/"+url.PathEscape(key)+"/coverage", placeholder, &coverage); err != nil {
			return err
		}
		entry := writesCoverage{Issue: placeholder, HasPlan: coverage.HasPlan, Requirements: []writesRequirement{}}
		for _, r := range coverage.Requirements {
			entry.Requirements = append(entry.Requirements, writesRequirement{Checks: r.Checks, PlanTasks: r.PlanTasks, TextBytes: len(r.Text)})
		}
		writes.Coverage = append(writes.Coverage, entry)
	}
	return nil
}

// captureSteps reads each steps target's tasks and step rows, every task id, session, agent,
// model and role key replaced by a placeholder, a type the answer skeleton does not keep too
// (stepType), each answer's model by its placeholder with its calls, and every report and rating
// reason by its size, a rating kept.
func (c *captureRun) captureSteps(ctx context.Context, keys []string, writes *writesFile) error {
	for _, key := range keys {
		placeholder, ok := c.ph.Issues[key]
		if !ok {
			return fmt.Errorf("the map holds no placeholder of a steps target")
		}
		var answer struct {
			Tasks []struct {
				Task    string    `json:"task"`
				Needs   *[]string `json:"needs"`
				Planned []struct {
					Name string `json:"name"`
				} `json:"planned"`
				Steps []struct {
					Step    int    `json:"step"`
					Kind    string `json:"kind"`
					Role    string `json:"role"`
					Type    string `json:"type"`
					Agent   string `json:"agent"`
					Session string `json:"session"`
					Model   string `json:"model"`
					Answers *[]struct {
						Model string `json:"model"`
						Calls int64  `json:"calls"`
					} `json:"answers"`
					Generation   int64      `json:"generation"`
					StartedAt    *time.Time `json:"started_at"`
					EndedAt      *time.Time `json:"ended_at"`
					Result       string     `json:"result"`
					ReturnedTo   *int       `json:"returned_to"`
					Report       *string    `json:"report"`
					Rating       *int       `json:"rating"`
					RatingReason *string    `json:"rating_reason"`
				} `json:"steps"`
			} `json:"tasks"`
		}
		if err := c.getJSON(ctx, "/api/v1/issues/"+url.PathEscape(key)+"/steps", placeholder, &answer); err != nil {
			return err
		}
		names := stepNames{tasks: map[string]string{}, values: map[string]string{}}
		entry := writesSteps{Issue: placeholder, Tasks: []writesTask{}}
		for _, t := range answer.Tasks {
			task := writesTask{Task: names.task(t.Task), Steps: []writesStep{}}
			if t.Needs != nil {
				needs := make([]string, 0, len(*t.Needs))
				for _, need := range *t.Needs {
					needs = append(needs, names.task(need))
				}
				task.Needs = &needs
			}
			for _, planned := range t.Planned {
				task.Planned = append(task.Planned, names.role(planned.Name))
			}
			for _, s := range t.Steps {
				step := writesStep{Step: s.Step, Kind: s.Kind, Role: names.role(s.Role), Generation: s.Generation,
					StartedAt: s.StartedAt, EndedAt: s.EndedAt, Result: s.Result, ReturnedTo: s.ReturnedTo,
					Type: names.stepType(s.Type), Agent: names.value("agent", s.Agent), Model: names.value("model", s.Model),
					Rating: s.Rating}
				if s.Session != "" {
					step.Session = c.ph.session(s.Session)
				}
				if s.Answers != nil {
					answers := make([]writesAnswer, len(*s.Answers))
					for at, a := range *s.Answers {
						answers[at] = writesAnswer{Model: names.value("model", a.Model), Calls: a.Calls}
					}
					step.Answers = &answers
				}
				if s.Report != nil {
					step.Report = &writesBytes{Bytes: len(*s.Report)}
				}
				if s.RatingReason != nil {
					step.RatingReason = &writesBytes{Bytes: len(*s.RatingReason)}
				}
				if task.Plan == nil || s.Generation > task.Plan.Generation {
					task.Plan = &writesPlanID{Generation: s.Generation}
				}
				task.Steps = append(task.Steps, step)
			}
			entry.Tasks = append(entry.Tasks, task)
		}
		writes.Steps = append(writes.Steps, entry)
	}
	return nil
}

// stepNames gives one issue's task ids and free values their placeholders: task-<n>, and
// <field>-<n> for each other value.
type stepNames struct {
	tasks, values map[string]string
}

func (n stepNames) task(id string) string {
	if placeholder, ok := n.tasks[id]; ok {
		return placeholder
	}
	placeholder := "task-" + strconv.Itoa(len(n.tasks)+1)
	n.tasks[id] = placeholder
	return placeholder
}

func (n stepNames) value(field, value string) string {
	if value == "" {
		return ""
	}
	key := field + "\x00" + value
	if placeholder, ok := n.values[key]; ok {
		return placeholder
	}
	placeholder := field + "-" + strconv.Itoa(len(n.values)+1)
	n.values[key] = placeholder
	return placeholder
}

// stepType is a step's type as writes.json holds it: the type itself where an answer's skeleton
// keeps it (skeletonEnum answers it unchanged, a word of the workflow, which skeletons.json holds
// as it is), so the stack's steps read answers production's types; any other its placeholder.
func (n stepNames) stepType(value string) string {
	if value != "" && skeletonEnum(value) == value {
		return value
	}
	return n.value("type", value)
}

// role is a step's role as the plan names it: the role, which is one of the workflow's words, and
// its key, which is free text, replaced.
func (n stepNames) role(name string) string {
	role, key, keyed := strings.Cut(name, ":")
	if !keyed {
		return role
	}
	return role + ":" + n.value("key", key)
}
