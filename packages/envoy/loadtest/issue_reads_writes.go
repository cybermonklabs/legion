package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// writes.json is what the capture (loadgen issue-reads-capture-writes) records of production's
// answers for the writes the SQL seed cannot make, sizes, structures, counts and placeholders
// alone (the contract of the run's tools, "writes.json"): each text target's newest version and
// which version its live text is, each served Markdown version's structure and each served JSON
// file version's gzip size (versions and files, beside the contract's three: the seed's filler is
// of the right size and no structure, so the writes give those versions theirs), each coverage
// target's requirements and what serves them, and each steps target's tasks and step rows.
type writesFile struct {
	Documents []writesDocument    `json:"documents"`
	Versions  []writesVersion     `json:"versions,omitempty"`
	Files     []writesFileVersion `json:"files,omitempty"`
	Coverage  []writesCoverage    `json:"coverage"`
	Steps     []writesSteps       `json:"steps"`
}

// writesDocument is one text target: its newest version's number, size and structure, the
// version its live text is (live), and the asks production's text read answered of its ask
// blocks, in document order (asks; null in a writes.json captured before it).
type writesDocument struct {
	Artifact  string      `json:"artifact"`
	OwnerKind string      `json:"owner_kind"`
	Owner     string      `json:"owner"`
	Newest    writesText  `json:"newest"`
	Live      writesLive  `json:"live"`
	Asks      []writesAsk `json:"asks"`
}

// writesAsk is the ask of one ask block as production's text read answers it: its state, how many
// options its answer selected, and whether it has an answer and an answerer.
type writesAsk struct {
	State      string `json:"state"`
	Selected   int    `json:"selected"`
	Answer     bool   `json:"answer"`
	AnsweredBy bool   `json:"answered_by"`
}

// uploadsNewest reports whether the writes upload d's newest version through the stack's API:
// every text target but an empty document, whose one version production's content-free create
// made. The server refuses an upload with no content to a document that exists, and the SQL seed
// holds the document's row, so the SQL seed writes that version, empty, as it writes every
// version of a document that is no text target.
func (d writesDocument) uploadsNewest() bool { return d.Newest.Bytes > 0 }

// writesText is one text: its version's number, its markdown's byte length and its top-level
// blocks in document order (documentStructure).
type writesText struct {
	Number int           `json:"number"`
	Bytes  int           `json:"bytes"`
	Blocks []writesBlock `json:"blocks"`
}

// writesBlock is one top-level block of a text: its type as the document schema names it, its
// markdown's byte length, and a table's rows or a list's items.
type writesBlock struct {
	Type  string `json:"type"`
	Bytes int    `json:"bytes"`
	Rows  int    `json:"rows,omitempty"`
}

// writesLive is which version production's text read answered the live text to be (versionOfText):
// newest (distance 0), older (distance versions below the newest) or none (unsettled). For older
// and none, Bytes and Blocks are the live text's size and structure, so the writes make a live
// text of them.
type writesLive struct {
	Matches  string        `json:"matches"`
	Distance int           `json:"distance"`
	Bytes    int           `json:"bytes,omitempty"`
	Blocks   []writesBlock `json:"blocks,omitempty"`
}

// writesVersion is one served Markdown version other than a text target's newest: its number,
// size and structure.
type writesVersion struct {
	Artifact  string        `json:"artifact"`
	OwnerKind string        `json:"owner_kind"`
	Owner     string        `json:"owner"`
	Number    int           `json:"number"`
	Bytes     int           `json:"bytes"`
	Blocks    []writesBlock `json:"blocks"`
}

// writesFileVersion is one served JSON file version: its size and its gzip size, production's
// bytes gzipped as the server's compression gzips an answer (gzipLength).
type writesFileVersion struct {
	Artifact  string `json:"artifact"`
	OwnerKind string `json:"owner_kind"`
	Owner     string `json:"owner"`
	Number    int    `json:"number"`
	Bytes     int64  `json:"bytes"`
	GzipBytes int64  `json:"gzip_bytes"`
}

// writesCoverage is production's GET /api/v1/issues/{key}/coverage of one issue, reduced to
// whether it has a plan and each requirement's count of check and plan_task blocks, in spec order.
type writesCoverage struct {
	Issue        string              `json:"issue"`
	HasPlan      bool                `json:"has_plan"`
	Requirements []writesRequirement `json:"requirements"`
}

// writesRequirement is one requirement of a coverage answer: its check and plan_task blocks, and
// the byte length of its text (text_bytes).
type writesRequirement struct {
	Checks    int `json:"checks"`
	PlanTasks int `json:"plan_tasks"`
	TextBytes int `json:"text_bytes"`
}

// writesSteps is production's GET /api/v1/issues/{key}/steps of one issue: its tasks, each with
// the steps its plan gives it and its step rows, every session, model and free text replaced by
// its placeholder or its size.
type writesSteps struct {
	Issue string       `json:"issue"`
	Tasks []writesTask `json:"tasks"`
}

type writesTask struct {
	Task    string        `json:"task"`
	Needs   *[]string     `json:"needs"`
	Planned []string      `json:"planned,omitempty"`
	Steps   []writesStep  `json:"steps"`
	Plan    *writesPlanID `json:"plan,omitempty"`
}

// writesPlanID is the generation a task's plan was written at.
type writesPlanID struct {
	Generation int64 `json:"generation"`
}

type writesStep struct {
	Step       int          `json:"step"`
	Kind       string       `json:"kind"`
	Role       string       `json:"role"`
	Type       string       `json:"type,omitempty"`
	Agent      string       `json:"agent,omitempty"`
	Session    string       `json:"session,omitempty"`
	Model      string       `json:"model,omitempty"`
	Generation int64        `json:"generation"`
	StartedAt  *time.Time   `json:"started_at,omitempty"`
	EndedAt    *time.Time   `json:"ended_at,omitempty"`
	Result     string       `json:"result,omitempty"`
	ReturnedTo *int         `json:"returned_to,omitempty"`
	Report     *writesBytes `json:"report,omitempty"`
}

// writesBytes stands for a free text by its length.
type writesBytes struct {
	Bytes int `json:"bytes"`
}

// writesActor is the session every write of loadgen issue-reads-writes names as its actor.
const writesActor = "loadgen-issue-reads-writes"

// issueReadsWriter makes the writes of one run on the stack.
type issueReadsWriter struct {
	api    *api
	pool   *pgxpool.Pool
	shapes []seedShape
	writes writesFile
	// artifacts is each artifact of the shapes by its owner's kind, its owner and its slug.
	artifacts map[artifactRef]*seedArtifact
	ids       map[artifactRef]string
	counts    map[string]int
}

// artifactRef names one artifact by its owner's kind, its owner and its slug.
type artifactRef struct{ ownerKind, owner, name string }

// refKey is the artifact's address (artifacts.ref_key).
func (r artifactRef) refKey() string {
	if r.ownerKind == "session" {
		return "agent/" + r.owner + "/" + r.name
	}
	return r.owner + "/" + r.name
}

// ownerPath is the v1 route prefix of an owner.
func (r artifactRef) ownerPath() string {
	switch r.ownerKind {
	case "project":
		return "/api/v1/projects/" + url.PathEscape(r.owner)
	case "session":
		return "/api/v1/agents/" + url.PathEscape(r.owner)
	}
	return "/api/v1/issues/" + url.PathEscape(r.owner)
}

// shapeArtifacts is every artifact of shapes by its reference.
func shapeArtifacts(shapes []seedShape) map[artifactRef]*seedArtifact {
	refs := map[artifactRef]*seedArtifact{}
	for s := range shapes {
		for a := range shapes[s].Artifacts {
			artifact := &shapes[s].Artifacts[a]
			kind, owner := artifact.OwnerKind, artifact.Owner
			if kind == "" {
				kind, owner = "issue", shapes[s].Key
			}
			refs[artifactRef{kind, owner, artifact.Name}] = artifact
		}
	}
	return refs
}

// runIssueReadsWrites is loadgen issue-reads-writes: on the stack after the SQL seed, with
// Dispatch running, the writes of writes.json, then targets.json from the stack's API.
//
// In order: each served Markdown version the capture recorded the structure of gets text of that
// structure at its size, written into its row in Postgres, as the seed wrote the row (the seed's
// filler is of the size and of no structure); each text target's newest version is uploaded
// through the stack's upload route, text of its structure that renders to its size, which stores
// the document's live state as an upload does; each coverage target's spec is uploaded the same
// way holding its requirement blocks, with documents whose check and plan_task blocks serve them
// in production's counts on its first seeded child (on the issue itself where it has none), and
// a plan document where production's has one and the shape none; and each steps target's plan
// and step rows through the daemon's routes.
//
// No HTTP route leaves a document's live text other than its newest version, since every upload
// or edit writes a version in the same transaction. So a text target whose live text production
// answered as an older version, or as none, gets its live state stored directly, after the API
// writes, as docs stores a live document's state (docs/persistence.go, doc_updates): text of the
// live structure is uploaded to a document of its own in project SRC, which no read of the run
// reads; for an older version that version's row is given the text that upload stored; and the
// scratch document's stored history (its doc_updates rows, the encoded live state) replaces the
// target's, under the document's advisory lock, with the change announced as docs announces a
// rebuild's (pg_notify on dispatch_doc_head and dispatch_doc_changed), so a room of it any process
// holds is reloaded. The text read then answers that text, whose version is the older one, or none.
//
// Last, every seeded artifact is read back through the stack's v2 lists into targets.json. A
// write the server refuses ends the command with a non-zero exit.
func runIssueReadsWrites(args []string) error {
	fs := flag.NewFlagSet("issue-reads-writes", flag.ExitOnError)
	var ep endpointFlags
	ep.register(fs)
	shapesFile := fs.String("shapes", "", "the shape file the SQL seed wrote (loadgen issue-reads-shapes)")
	writesPath := fs.String("writes", "", "writes.json (loadgen issue-reads-capture-writes)")
	targetsOut := fs.String("targets-out", "", "targets.json, written from the stack's API after the writes")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *shapesFile == "" || *writesPath == "" || *targetsOut == "" {
		return errors.New("-shapes, -writes and -targets-out are required")
	}
	var shapes []seedShape
	var writes writesFile
	if err := readJSONFile(*shapesFile, &shapes); err != nil {
		return err
	}
	if err := readJSONFile(*writesPath, &writes); err != nil {
		return err
	}
	ctx := context.Background()
	e, err := ep.resolve()
	if err != nil {
		return err
	}
	if err := checkStack(ctx, e); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, e.pg)
	if err != nil {
		return err
	}
	defer pool.Close()
	w := &issueReadsWriter{api: newAPI(e.dispatch, e.token, 16), pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}}
	if err := w.resolveIDs(ctx); err != nil {
		return err
	}
	for _, step := range []struct {
		what string
		run  func(context.Context) error
	}{
		{"the served versions' text", w.writeVersions},
		{"the text targets' newest versions", w.writeNewest},
		{"the coverage targets' specs and serving blocks", w.writeCoverage},
		{"the steps targets' plans and step rows", w.writeSteps},
		{"the live states no route leaves", w.writeLive},
	} {
		started := time.Now()
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
		fmt.Printf("issue-reads-writes: %s in %s\n", step.what, time.Since(started).Round(time.Millisecond))
	}
	targets, err := w.readTargets(ctx)
	if err != nil {
		return fmt.Errorf("read targets.json from the stack: %w", err)
	}
	if err := writeJSONOut(*targetsOut, targets, false); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(w.counts)) {
		fmt.Printf("issue-reads-writes: %6d %s\n", w.counts[name], name)
	}
	fmt.Printf("issue-reads-writes: targets.json holds %d issues and %d artifacts\n", len(targets.Issues), len(targets.Artifacts))
	return nil
}

// resolveIDs reads every artifact of the shapes' stack id by its address, in batches.
func (w *issueReadsWriter) resolveIDs(ctx context.Context) error {
	refs := make([]artifactRef, 0, len(w.artifacts))
	for ref := range w.artifacts {
		refs = append(refs, ref)
	}
	byKey := map[string]artifactRef{}
	keys := make([]string, 0, len(refs))
	for _, ref := range refs {
		byKey[ref.refKey()] = ref
		keys = append(keys, ref.refKey())
	}
	for start := 0; start < len(keys); start += 10000 {
		rows, err := w.pool.Query(ctx, `select ref_key, id::text from public.artifacts where ref_key = any($1)`, keys[start:min(start+10000, len(keys))])
		if err != nil {
			return err
		}
		for rows.Next() {
			var key, id string
			if err := rows.Scan(&key, &id); err != nil {
				rows.Close()
				return err
			}
			w.ids[byKey[key]] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if missing := len(refs) - len(w.ids); missing > 0 {
		return fmt.Errorf("%d artifacts of the shapes are not on the stack: was the shape file seeded?", missing)
	}
	return nil
}

// writeVersions gives each served Markdown version writes.json records the structure of text of
// that structure at its size, in its row.
func (w *issueReadsWriter) writeVersions(ctx context.Context) error {
	for _, v := range w.writes.Versions {
		ref := artifactRef{v.OwnerKind, v.Owner, v.Artifact}
		id, ok := w.ids[ref]
		if !ok {
			return fmt.Errorf("version %d of %s: no such artifact on the stack", v.Number, ref.refKey())
		}
		text, err := structuredMarkdown(ref.refKey()+"@"+strconv.Itoa(v.Number), v.Bytes, v.Blocks, typedIDs("v"))
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.Number, ref.refKey(), err)
		}
		tag, err := w.pool.Exec(ctx, `update public.artifact_versions set markdown = $3 where artifact_id = $1 and number = $2 and markdown is not null`,
			id, v.Number, text)
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.Number, ref.refKey(), err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("version %d of %s: the seed wrote no Markdown version of that number", v.Number, ref.refKey())
		}
		w.counts["served Markdown versions given their structure"]++
	}
	return nil
}

// upload uploads text as the next version of the document ref, refusing an answer other than
// success, and where want is a version reads back the version it wrote, refusing any other. An
// upload with no version to hold (want 0) reads nothing back: the server stores a name it slugs
// (plan.md as plan-md) at an address ref.refKey() does not give.
func (w *issueReadsWriter) upload(ctx context.Context, ref artifactRef, text string, want int) error {
	body := map[string]any{"name": ref.name, "content": text, "actor": sessionActor(writesActor)}
	res := w.api.callRetry(ctx, "POST", ref.ownerPath()+"/artifacts", who{}, body)
	if !res.ok() {
		return fmt.Errorf("upload %s: %d %s", ref.refKey(), res.status, trunc(res.body))
	}
	if want == 0 {
		return nil
	}
	var number int
	if err := w.pool.QueryRow(ctx, `select max(v.number) from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id where a.ref_key = $1`,
		ref.refKey()).Scan(&number); err != nil {
		return err
	}
	if number != want {
		return fmt.Errorf("the upload of %s wrote version %d, and writes.json gives its newest as %d", ref.refKey(), number, want)
	}
	return nil
}

// writeNewest uploads each text target's newest version: text of its structure at its size.
func (w *issueReadsWriter) writeNewest(ctx context.Context) error {
	coverage := map[string]writesCoverage{}
	for _, c := range w.writes.Coverage {
		coverage[c.Issue] = c
	}
	for _, d := range w.writes.Documents {
		if !d.uploadsNewest() {
			w.counts["empty documents whose version the SQL seed wrote"]++
			continue
		}
		ref := artifactRef{d.OwnerKind, d.Owner, d.Artifact}
		artifact := w.artifacts[ref]
		if artifact == nil || !artifact.TextTarget {
			return fmt.Errorf("%s is no text target of the shapes: give issue-reads-shapes writes.json (-text-targets)", ref.refKey())
		}
		attrs := typedIDs("t")
		if _, ok := coverage[d.Owner]; ok && d.OwnerKind == "issue" && artifact.Primary {
			attrs = requirementIDs(typedIDs("t"))
		}
		text, err := structuredMarkdown(ref.refKey(), d.Newest.Bytes, d.Newest.Blocks, attrs)
		if err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		if err := w.upload(ctx, ref, text, d.Newest.Number); err != nil {
			return err
		}
		w.counts["text targets' newest versions uploaded"]++
	}
	return nil
}

// requirementIDs names the spec's requirement blocks r1, r2, ..., and every other typed block as
// fallback does.
func requirementIDs(fallback textAttrs) textAttrs {
	seen := 0
	return func(index int, block writesBlock) string {
		if block.Type == "requirement" {
			seen++
			return "#r" + strconv.Itoa(seen)
		}
		return fallback(index, block)
	}
}

// writeCoverage writes each coverage target's requirements and what serves them. The spec is the
// issue's primary document; where writes.json names it a text target its newest was written with
// its requirement blocks (writeNewest), and otherwise its newest is written here, that many
// requirement blocks at the spec's mean version size. The check and plan_task blocks serving the
// requirements go into two documents of the issue's first seeded child, which no count of the
// shapes holds, or of the issue itself where it has no child. A plan document is written on the
// issue where production's coverage has one and no document of the shape plays the plan role.
func (w *issueReadsWriter) writeCoverage(ctx context.Context) error {
	documents := map[artifactRef]bool{}
	for _, d := range w.writes.Documents {
		documents[artifactRef{d.OwnerKind, d.Owner, d.Artifact}] = true
	}
	for _, c := range w.writes.Coverage {
		if len(c.Requirements) == 0 {
			continue
		}
		var spec *seedArtifact
		var specRef artifactRef
		hasPlan := false
		for ref, a := range w.artifacts {
			if ref.ownerKind == "issue" && ref.owner == c.Issue {
				if a.Primary {
					spec, specRef = a, ref
				}
				hasPlan = hasPlan || a.Role == "plan"
			}
		}
		if spec == nil || !spec.TextTarget {
			w.counts["coverage targets with no spec the seed left the newest of (left out)"]++
			continue
		}
		if !documents[specRef] {
			blocks := make([]writesBlock, 0, len(c.Requirements)+1)
			size := int(spec.Bytes / int64(max(spec.Versions, 1)))
			for range c.Requirements {
				blocks = append(blocks, writesBlock{Type: "requirement", Bytes: 64})
			}
			blocks = append(blocks, writesBlock{Type: "paragraph", Bytes: max(size-64*len(c.Requirements), 16)})
			text, err := structuredMarkdown(specRef.refKey(), max(size, 80*len(c.Requirements)+16), blocks, requirementIDs(typedIDs("t")))
			if err != nil {
				return fmt.Errorf("the spec of %s: %w", c.Issue, err)
			}
			if err := w.upload(ctx, specRef, text, spec.newest()); err != nil {
				return err
			}
		}
		holder := c.Issue
		var child string
		if err := w.pool.QueryRow(ctx, `select coalesce((select key from public.issues where parent_key = $1 order by number limit 1), '')`,
			c.Issue).Scan(&child); err != nil {
			return err
		}
		if child != "" {
			holder = child
		} else {
			w.counts["coverage targets whose serving documents the issue itself holds (a document more than the census)"]++
		}
		var checks, tasks []string
		for index, r := range c.Requirements {
			// A serving block names the requirement in the form Dispatch writes a block reference
			// (text.CanonicalBlockRef): dispatch://KEY/artifact/<slug>#b-<id>, the seeded slug being
			// the spec's placeholder, so it resolves to KEY/<slug>, the node the block index holds the
			// spec's blocks under (text.TargetID). dispatch://KEY/spec names KEY/spec, which only a
			// document of slug spec holds, and the server refuses a pointer at a block no document
			// holds (pmdoc.CheckBlockPointers).
			serves := "dispatch://" + c.Issue + "/artifact/" + specRef.name + "#b-r" + strconv.Itoa(index+1)
			for n := range r.Checks {
				checks = append(checks, fmt.Sprintf(":::check{#k%d-%d serves=%q surface=\"cli\" run=\"go test ./...\"}\nThe check %d of requirement %d.\n:::", index+1, n+1, serves, n+1, index+1))
			}
			for n := range r.PlanTasks {
				tasks = append(tasks, fmt.Sprintf(":::plan_task{#p%d-%d serves=%q}\nThe task %d of requirement %d.\n:::", index+1, n+1, serves, n+1, index+1))
			}
		}
		if len(checks) > 0 {
			if err := w.upload(ctx, artifactRef{"issue", holder, "coverage-checks-" + strings.ToLower(c.Issue)}, strings.Join(checks, "\n\n")+"\n", 0); err != nil {
				return err
			}
		}
		if c.HasPlan && !hasPlan {
			if err := w.upload(ctx, artifactRef{"issue", c.Issue, "plan.md"}, "The plan.\n", 0); err != nil {
				return err
			}
			w.counts["coverage targets given a plan document the census did not hold"]++
		}
		if len(tasks) > 0 {
			if err := w.upload(ctx, artifactRef{"issue", holder, "coverage-plan-" + strings.ToLower(c.Issue)}, strings.Join(tasks, "\n\n")+"\n", 0); err != nil {
				return err
			}
		}
		w.counts["coverage targets written"]++
	}
	return nil
}

// writeSteps writes each steps target's plan and step rows through the daemon's routes, as the
// project's Legion daemon writes them under the shared token: one plan of the tasks in order, each
// with the steps its plan gave it and its needs, and each step row, its report text of its size.
func (w *issueReadsWriter) writeSteps(ctx context.Context) error {
	for _, s := range w.writes.Steps {
		project, _, _ := strings.Cut(s.Issue, "-")
		actor := sessionActor(oauthwire.LegionDaemonSessionPrefix + project)
		generation := int64(1)
		tasks := make([]map[string]any, 0, len(s.Tasks))
		for _, t := range s.Tasks {
			steps := t.Planned
			if len(steps) == 0 {
				for _, step := range t.Steps {
					steps = append(steps, step.Role)
				}
			}
			if t.Plan != nil {
				generation = t.Plan.Generation
			}
			task := map[string]any{"id": t.Task, "steps": steps}
			if t.Needs != nil {
				task["needs"] = *t.Needs
			}
			tasks = append(tasks, task)
		}
		if len(tasks) > 0 {
			plan := uuid.NewSHA1(uuid.NameSpaceURL, []byte("issue-reads-plan/"+s.Issue)).String()
			res := w.api.callRetry(ctx, "PUT", "/api/v1/issues/"+url.PathEscape(s.Issue)+"/plans/"+plan, who{},
				map[string]any{"actor": actor, "generation": generation, "source": "default", "tasks": tasks})
			if !res.ok() {
				return fmt.Errorf("the plan of %s: %d %s", s.Issue, res.status, trunc(res.body))
			}
		}
		for _, t := range s.Tasks {
			for index, step := range t.Steps {
				body := map[string]any{"actor": actor, "task": t.Task, "step": step.Step, "kind": step.Kind, "role": step.Role,
					"generation": step.Generation}
				for name, value := range map[string]string{"type": step.Type, "agent": step.Agent, "session": step.Session,
					"model": step.Model, "result": step.Result} {
					if value != "" {
						body[name] = value
					}
				}
				if step.StartedAt != nil {
					body["started_at"] = step.StartedAt
				}
				if step.EndedAt != nil {
					body["ended_at"] = step.EndedAt
				}
				if step.ReturnedTo != nil {
					body["returned_to"] = *step.ReturnedTo
				}
				if step.Report != nil && step.Report.Bytes > 0 {
					// A step's report is the id of the handoff its run's completion named (a uuid,
					// the 36 bytes production's held): one of the run's own, as its id is.
					body["report"] = uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("issue-reads-report/%s/%s/%d", s.Issue, t.Task, index))).String()
				}
				id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("issue-reads-step/%s/%s/%d", s.Issue, t.Task, index))).String()
				res := w.api.callRetry(ctx, "PUT", "/api/v1/issues/"+url.PathEscape(s.Issue)+"/steps/"+id, who{}, body)
				if !res.ok() {
					return fmt.Errorf("step %d of task %s of %s: %d %s", step.Step, t.Task, s.Issue, res.status, trunc(res.body))
				}
				w.counts["step rows written"]++
			}
		}
	}
	return nil
}

// scratchProject holds the documents whose stored history a live state is made from.
const scratchProject = sourcesProject

// writeLive stores, for each text target whose live text production answered as an older
// version or as none, a live state of text of the live structure (runIssueReadsWrites says how).
func (w *issueReadsWriter) writeLive(ctx context.Context) error {
	if err := w.ensureScratchProject(ctx); err != nil {
		return err
	}
	for _, d := range w.writes.Documents {
		if d.Live.Matches == "newest" || d.Live.Matches == "" {
			continue
		}
		ref := artifactRef{d.OwnerKind, d.Owner, d.Artifact}
		target := w.ids[ref]
		var older int
		switch d.Live.Matches {
		case "older":
			older = d.Newest.Number - d.Live.Distance
			if d.Live.Distance < 1 || older < 1 {
				return fmt.Errorf("%s: live text %d versions below the newest, %d", ref.refKey(), d.Live.Distance, d.Newest.Number)
			}
		case "none":
		default:
			return fmt.Errorf("%s: live text matches %q, not newest, older or none", ref.refKey(), d.Live.Matches)
		}
		size, blocks := d.Live.Bytes, d.Live.Blocks
		if size == 0 {
			size, blocks = d.Newest.Bytes, d.Newest.Blocks
		}
		text, err := structuredMarkdown(ref.refKey()+" live", size, blocks, typedIDs("l"))
		if err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		scratch := artifactRef{"project", scratchProject, "live-" + strings.ReplaceAll(strings.ToLower(d.Owner), "_", "-") + "-" + d.Artifact}
		if err := w.upload(ctx, scratch, text, 0); err != nil {
			return err
		}
		if err := w.copyLiveState(ctx, scratch.refKey(), target, older); err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		w.counts["live states stored directly ("+d.Live.Matches+")"]++
	}
	return nil
}

// ensureScratchProject creates the scratch documents' project where the seed made none.
func (w *issueReadsWriter) ensureScratchProject(ctx context.Context) error {
	var held bool
	if err := w.pool.QueryRow(ctx, `select exists (select 1 from public.projects where key = $1)`, scratchProject).Scan(&held); err != nil {
		return err
	}
	if held {
		return nil
	}
	res := w.api.callRetry(ctx, "POST", "/api/v1/projects", who{person: seedPerson},
		map[string]any{"key": scratchProject, "name": "Issue-read run sources"})
	if !res.ok() {
		return fmt.Errorf("create project %s: %d %s", scratchProject, res.status, trunc(res.body))
	}
	return nil
}

// copyLiveState gives the document target the stored history of the document at scratch, under
// target's advisory lock (docs' lockDocumentRoom), and announces the change as docs announces a
// rebuild's. Where older is a version number, that version's row first takes the markdown the
// scratch document's upload stored, the text its live state renders.
func (w *issueReadsWriter) copyLiveState(ctx context.Context, scratch, target string, older int) error {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var source, stored string
	if err := tx.QueryRow(ctx, `
		select a.id::text, v.markdown from public.artifacts a
		join public.artifact_versions v on v.artifact_id = a.id
		where a.ref_key = $1 order by v.number desc limit 1`, scratch).Scan(&source, &stored); err != nil {
		return fmt.Errorf("read the scratch document %s: %w", scratch, err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, target); err != nil {
		return err
	}
	if older > 0 {
		tag, err := tx.Exec(ctx, `update public.artifact_versions set markdown = $3 where artifact_id = $1 and number = $2 and markdown is not null`,
			target, older, stored)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("version %d holds no Markdown to make the live text", older)
		}
	}
	batch := &pgx.Batch{}
	for _, table := range []string{"doc_updates", "doc_checkpoints", "doc_snapshots", "doc_compaction_owed"} {
		batch.Queue(`delete from public.`+table+` where artifact_id = $1`, target)
	}
	batch.Queue(`insert into public.doc_updates (artifact_id, version, update, content_changed)
		select $1, version, update, content_changed from public.doc_updates where artifact_id = $2`, target, source)
	batch.Queue(`select pg_notify('dispatch_doc_head', json_build_object('r', $1::text, 'v',
		(select coalesce(max(version), 0) from public.doc_updates where artifact_id = $1::uuid), 'p', 'loadgen')::text),
		pg_notify('dispatch_doc_changed', $1::text)`, target)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readTargets reads every seeded issue and artifact back from the stack's API: each issue the
// shapes name, and each owner's artifacts from its v2 list, page by page, under a person's
// credential for a session's, which its list needs.
func (w *issueReadsWriter) readTargets(ctx context.Context) (issueReadsTargets, error) {
	targets := issueReadsTargets{Issues: map[string]seededIssue{}, Artifacts: map[string]seededArtifact{}}
	owners := map[artifactRef]bool{}
	for _, shape := range w.shapes {
		if shape.Key != "" {
			project, _, _ := strings.Cut(shape.Key, "-")
			targets.Issues[shape.Key] = seededIssue{Project: project}
			owners[artifactRef{"issue", shape.Key, ""}] = true
		}
	}
	for ref := range w.artifacts {
		owners[artifactRef{ref.ownerKind, ref.owner, ""}] = true
		if ref.ownerKind == "issue" {
			project, _, _ := strings.Cut(ref.owner, "-")
			targets.Issues[ref.owner] = seededIssue{Project: project}
		}
	}
	type row struct {
		ID            string `json:"id"`
		Slug          string `json:"slug"`
		Name          string `json:"name"`
		Kind          string `json:"kind"`
		LatestVersion *int   `json:"latest_version"`
	}
	keys := make([]artifactRef, 0, len(owners))
	for owner := range owners {
		keys = append(keys, owner)
	}
	slices.SortFunc(keys, func(x, y artifactRef) int { return strings.Compare(x.ownerKind+x.owner, y.ownerKind+y.owner) })
	for _, owner := range keys {
		path, as := "/api/v2/issues/"+url.PathEscape(owner.owner)+"/artifacts", who{}
		switch owner.ownerKind {
		case "project":
			path = "/api/v2/projects/" + url.PathEscape(owner.owner) + "/artifacts?issue=none"
		case "session":
			path, as = "/api/v2/agents/"+url.PathEscape(owner.owner)+"/artifacts", who{person: issueReadsPerson}
		}
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		for offset := 0; ; offset += 200 {
			res := w.api.callRetry(ctx, "GET", path+separator+"limit=200&offset="+strconv.Itoa(offset), as, nil)
			if !res.ok() {
				return targets, fmt.Errorf("GET %s: %d %s", path, res.status, trunc(res.body))
			}
			var page struct {
				Items []row `json:"items"`
				Total int   `json:"total"`
			}
			if err := json.Unmarshal(res.body, &page); err != nil {
				return targets, fmt.Errorf("GET %s: %w", path, err)
			}
			for _, item := range page.Items {
				newest := 0
				if item.LatestVersion != nil {
					newest = *item.LatestVersion
				}
				targets.Artifacts[item.Slug] = seededArtifact{ID: item.ID, OwnerKind: owner.ownerKind, Owner: owner.owner,
					Slug: item.Slug, Filename: item.Name, Newest: newest, Kind: item.Kind}
			}
			if offset+len(page.Items) >= page.Total || len(page.Items) == 0 {
				break
			}
		}
	}
	return targets, nil
}
