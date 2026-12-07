package seedissueshape

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// issueReadBacks are the counts the seed reads back of each issue it shapes, each over the
// issue's key as $1, named as the report prints them.
var issueReadBacks = map[string]string{
	"issue_artifacts": `select count(*) from artifacts where issue_key = $1`,
	"issue_versions":  `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = $1`,
	"children":        `select count(*) from issues where parent_key = $1`,
	// The subtree as refs.IssueDescendants walks it, to refs.IssueDepthCap.
	"subtree_size": `with recursive walk (key, depth) as (
		select key, 1 from issues where parent_key = $1
		union select c.key, w.depth + 1 from walk w join issues c on c.parent_key = w.key where w.depth < ` + strconv.Itoa(refs.IssueDepthCap) + `)
		select count(distinct key) from walk`,
	"subtree_depth": `with recursive walk (key, depth) as (
		select key, 1 from issues where parent_key = $1
		union select c.key, w.depth + 1 from walk w join issues c on c.parent_key = w.key where w.depth < ` + strconv.Itoa(refs.IssueDepthCap) + `)
		select coalesce(max(depth), 0) from walk`,
	"blocked_issues": `select count(*) from issue_links where target_key = $1 and kind = 'blocked_by'`,
	// Each ask's state as askNodeStateOf (api/ask_rows.go) reads it, the state
	// listIssueAsksQueryOpen and its siblings pick by: the row's where the row names no node, else
	// the newest answer_state its node holds while it asserts, else open.
	"open_asks":     askStateCount("open"),
	"answered_asks": askStateCount("answered"),
	"resolved_asks": askStateCount("resolved"),
	"own_comments":  `select count(*) from comments where issue_key = $1`,
	"session_claim": `select count(*) from issues where key = $1 and claimed_by->>'kind' = 'session' and claimed_at is not null`,
	// A person's claim is any claim no session holds: the seed's own names a user, and a claim the
	// facts give is written as production's actor, whatever its kind.
	"person_claim": `select count(*) from issues where key = $1 and claimed_by->>'kind' is distinct from 'session' and claimed_at is not null`,
	"routed":       `select count(*) from issues where key = $1 and route is not null`,
	// The issue.created event a read at a cut finds the issue by, at the issue's created_at.
	"created_events": `select count(*) from events e join issues i on i.key = e.issue_key
		where e.issue_key = $1 and e.type = 'issue.created' and e.created_at = i.created_at`,
	"block_tuple_rows":   `select count(*) from graph_tuples where to_kind = 'issue' and to_id = $1 and from_kind = 'block'`,
	"block_refs_carried": `select count(*) from block_refs where to_kind = 'issue' and to_id = $1 and node_kind = 'block'`,
	"mentions":           `select count(*) from refs where to_kind = 'issue' and to_id = $1`,
	"mentions_owed_an_excerpt": `select count(*) from refs where to_kind = 'issue' and to_id = $1 and from_kind = 'artifact'
		and excerpt_version is null`,
	"comment_block_links":      itemLinkCount("comment"),
	"message_block_links":      itemLinkCount("message"),
	"ask_block_links":          itemLinkCount("ask"),
	"graph_edges_to_the_issue": `select count(*) from graph_edges where to_kind = 'issue' and to_id = $1`,
}

// askStateCount counts the issue's asks whose state askNodeStateOf reads as state.
func askStateCount(state string) string {
	return `select count(*) from asks a where a.issue_key = $1 and (case when a.node_kind is null then a.state else coalesce((
		select f.to_id from (
			select distinct on (gt.kind) gt.to_id, gt.asserted from graph_tuples gt
			where gt.from_kind = 'ask' and gt.from_id = a.id::text and gt.kind = 'answer_state' and gt.to_kind = 'value'
			order by gt.kind, gt.seq desc) f where f.asserted offset 0), 'open') end) = '` + state + `'`
}

// itemLinkCount counts the links into the issue at a current block of an item of kind, the item
// arm of the backlink count (itemBlockLinks, itemBlockCurrent).
func itemLinkCount(kind string) string {
	return `select count(*) from ` + kind + `_block_refs r join ` + kind + `_blocks b on b.` + kind + `_id = r.` + kind +
		`_id and b.block_id = r.block_id where r.to_kind = 'issue' and r.to_id = $1 and b.position is not null`
}

// uncheckedCounts are the counts of issueReadBacks no number of a shape states, each with why.
var uncheckedCounts = map[string]string{
	"graph_edges_to_the_issue": "graph_edges is a view of many arms - the mentions, the children, the blocking link, " +
		"the carried block links block_ref_listed lists, each item kind's current block links and more - and which " +
		"of the seed's rows each arm lists is the view's rule, not a count of the shape",
}

// ownedCounts is, for each issue key, the artifacts every shape gives it and the versions the
// seed writes of them (the newest of a text target left to the run's writes).
type ownedCounts map[string]struct{ artifacts, versions int }

func newOwnedCounts(shapes []Shape) ownedCounts {
	owned := ownedCounts{}
	for _, shape := range shapes {
		artifacts := shape.Artifacts
		if shape.aggregate() {
			artifacts = shape.aggregateArtifacts()
		}
		for _, a := range artifacts {
			kind, owner := a.owner(ownerIssue, shape.Key)
			if kind != ownerIssue {
				continue
			}
			counts := owned[owner]
			counts.artifacts++
			counts.versions += a.writtenVersions()
			owned[owner] = counts
		}
	}
	return owned
}

// writtenVersions is how many versions the SQL seed writes of a.
func (a Artifact) writtenVersions() int {
	if a.TextTarget {
		return a.Versions - 1
	}
	return a.Versions
}

// wantCounts is each count of issueReadBacks the shape implies, the issue's artifacts and their
// versions as every shape gives them (owned).
func wantCounts(shape Shape, owned ownedCounts) map[string]int64 {
	tree := shape.subtree()
	claim := func(kind string) int64 {
		if shape.Claim != nil && shape.Claim.Kind == kind {
			return 1
		}
		return 0
	}
	routed := int64(0)
	if shape.Route != "" {
		routed = 1
	}
	return map[string]int64{
		"issue_artifacts":          int64(owned[shape.Key].artifacts),
		"issue_versions":           int64(owned[shape.Key].versions),
		"children":                 int64(shape.Children),
		"subtree_size":             int64(tree.Size),
		"subtree_depth":            int64(tree.Depth),
		"blocked_issues":           int64(shape.BlockedIssues),
		"open_asks":                int64(shape.OpenAsks),
		"answered_asks":            int64(shape.AnsweredAsks),
		"resolved_asks":            int64(shape.ResolvedAsks),
		"own_comments":             int64(shape.OwnComments),
		"session_claim":            claim("session"),
		"person_claim":             claim("person"),
		"routed":                   routed,
		"created_events":           1,
		"block_tuple_rows":         int64(shape.TupleRows),
		"block_refs_carried":       int64(shape.CurrentRelations),
		"mentions":                 int64(shape.DocumentMentions + shape.Comments.Items + shape.Messages.Items + shape.Asks.Items),
		"mentions_owed_an_excerpt": 0,
		"comment_block_links":      int64(shape.Comments.Links),
		"message_block_links":      int64(shape.Messages.Links),
		"ask_block_links":          int64(shape.Asks.Links),
	}
}

// IssueCounts is what the seed read back of one issue.
type IssueCounts struct {
	Issue  string           `json:"issue"`
	Counts map[string]int64 `json:"counts"`
}

// readIssueCounts reads every count of issueReadBacks of the issue key.
func readIssueCounts(ctx context.Context, q queryer, key string) (map[string]int64, error) {
	counts := map[string]int64{}
	for _, name := range slices.Sorted(maps.Keys(issueReadBacks)) {
		var count int64
		if err := q.QueryRow(ctx, issueReadBacks[name], key).Scan(&count); err != nil {
			return nil, fmt.Errorf("read back %s of %s: %w", name, key, err)
		}
		counts[name] = count
	}
	return counts, nil
}

// countMismatches is a line for each count of counts that differs from want, or that want holds
// and counts lacks.
func countMismatches(key string, counts, want map[string]int64) []string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		got, read := counts[name]
		switch {
		case !read:
			lines = append(lines, fmt.Sprintf("%s: the seed reads no %s back, which the shape implies a count of", key, name))
		case got != want[name]:
			lines = append(lines, fmt.Sprintf("%s: %s is %d, and the shape implies %d", key, name, got, want[name]))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		if _, held := want[name]; !held {
			if _, unchecked := uncheckedCounts[name]; !unchecked {
				lines = append(lines, fmt.Sprintf("%s: the seed reads %s back and holds it to nothing", key, name))
			}
		}
	}
	return lines
}

// refKey is the address of an artifact (artifacts.ref_key): agent/<session>/<slug> for a
// session's, <owner>/<slug> for any other.
func refKey(ownerKind, owner, slug string) string {
	if ownerKind == ownerSession {
		return "agent/" + owner + "/" + slug
	}
	return owner + "/" + slug
}

// artifactMismatches is a line for each artifact of the shapes the database does not hold as
// the shapes give it: of its kind, with the versions the seed writes of it, its stored version
// count (its row of artifact_version_counts, where the schema holds the table and the artifact a
// row) equal to them; and for each served file version whose row is not its size, or holds bytes
// where production's are an object, or none where they are in the row.
func artifactMismatches(ctx context.Context, q queryer, shapes []Shape) ([]string, error) {
	var refs, kinds, servedRefs, servedSources []string
	var versions, servedNumbers []int
	var servedSizes []int64
	for _, shape := range shapes {
		artifacts := shape.Artifacts
		if shape.aggregate() {
			artifacts = shape.aggregateArtifacts()
		}
		for _, a := range artifacts {
			kind, owner := a.owner(ownerIssue, shape.Key)
			ref := refKey(kind, owner, a.Name)
			refs, kinds, versions = append(refs, ref), append(kinds, a.Kind), append(versions, a.writtenVersions())
			for _, r := range a.Reads {
				if r.Served && r.Representation == representationBytes && (r.Number != a.newest() || !a.TextTarget) {
					servedRefs, servedNumbers = append(servedRefs, ref), append(servedNumbers, r.Number)
					servedSizes, servedSources = append(servedSizes, r.Bytes), append(servedSources, r.Source)
				}
			}
		}
	}
	// artifact_version_counts is migration 20261203071000's: a database seeded at an earlier schema
	// (ISSUE_SHAPE_MIGRATE_THROUGH) holds no such table. An artifact with no row there has a count
	// not stored yet, which every reader counts with count(*), so only a stored count can differ.
	var countKept bool
	if err := q.QueryRow(ctx, `select to_regclass('artifact_version_counts') is not null`).Scan(&countKept); err != nil {
		return nil, fmt.Errorf("read whether the schema keeps version counts: %w", err)
	}
	versionCount, keptJoin, countDiffers := "null::int", "", ""
	if countKept {
		versionCount = "kept.version_count"
		keptJoin = " left join artifact_version_counts kept on kept.artifact_id = a.id"
		countDiffers = " or kept.version_count <> c.versions"
	}
	var lines []string
	for start := 0; start < len(refs); start += versionBatch {
		end := min(start+versionBatch, len(refs))
		rows, err := q.Query(ctx, `
			select e.ref, e.kind, e.versions, a.kind, coalesce(c.versions, 0), `+versionCount+`
			from unnest($1::text[], $2::text[], $3::int[]) e(ref, kind, versions)
			left join artifacts a on a.ref_key = e.ref
			left join lateral (select count(*) as versions from artifact_versions v where v.artifact_id = a.id) c on true`+keptJoin+`
			where a.id is null or a.kind <> e.kind or c.versions <> e.versions`+countDiffers,
			refs[start:end], kinds[start:end], versions[start:end])
		if err != nil {
			return nil, fmt.Errorf("read back the artifacts: %w", err)
		}
		for rows.Next() {
			var ref, kind string
			var want int
			var gotKind *string
			var got int64
			var counted *int
			if err := rows.Scan(&ref, &kind, &want, &gotKind, &got, &counted); err != nil {
				rows.Close()
				return nil, err
			}
			switch gotKind {
			case nil:
				lines = append(lines, fmt.Sprintf("artifact %s: not written", ref))
			default:
				kept := ""
				if countKept {
					kept = fmt.Sprintf(" (version_count %v)", deref(counted))
				}
				lines = append(lines, fmt.Sprintf("artifact %s: a %s of %d versions%s, and the shape gives a %s of %d",
					ref, *gotKind, got, kept, kind, want))
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(servedRefs) == 0 {
		return lines, nil
	}
	rows, err := q.Query(ctx, `
		select e.ref, e.number, e.size, e.source, v.size, v.content is not null, v.sha256 is not null
		from unnest($1::text[], $2::int[], $3::bigint[], $4::text[]) e(ref, number, size, source)
		left join artifacts a on a.ref_key = e.ref
		left join artifact_versions v on v.artifact_id = a.id and v.number = e.number
		where v.id is null or v.size <> e.size or v.sha256 is null or (v.content is not null) <> (e.source = 'row')
		   or (v.content is not null and octet_length(v.content) <> e.size)`,
		servedRefs, servedNumbers, servedSizes, servedSources)
	if err != nil {
		return nil, fmt.Errorf("read back the served versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref, source string
		var number int
		var size int64
		var gotSize *int64
		var inRow, hashed *bool
		if err := rows.Scan(&ref, &number, &size, &source, &gotSize, &inRow, &hashed); err != nil {
			return nil, err
		}
		lines = append(lines, fmt.Sprintf("served version %d of %s: size %v, bytes in the row %v, hashed %v; the shape gives %d bytes from %s",
			number, ref, deref(gotSize), deref(inRow), deref(hashed), size, source))
	}
	return lines, rows.Err()
}

func deref[T any](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}
