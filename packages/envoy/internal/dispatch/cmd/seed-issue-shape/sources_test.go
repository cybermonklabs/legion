package seedissueshape

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"strings"
)

type step struct {
	what      string
	statement string
	args      []any
}

func sourceSteps(host string, shapes []Shape, cites citing) []step {
	var keys, projects, prefixes []string
	var documents, relations, current, tuples, mentions []int
	for _, shape := range shapes {
		prefix := "cite-"
		if len(shapes) > 1 {
			prefix += strings.ToLower(shape.Key) + "-"
		}
		keys, projects, prefixes = append(keys, shape.Key), append(projects, shape.sourcesProject()), append(prefixes, prefix)
		documents, relations = append(documents, shape.CitingDocuments), append(relations, shape.BlockRelations)
		current, tuples = append(current, shape.CurrentRelations), append(tuples, shape.TupleRows)
		mentions = append(mentions, shape.DocumentMentions)
	}
	all := []step{
		{"create the citing documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select $1, s.project, s.prefix || n, s.prefix || n, 'doc', $2::jsonb
			from unnest($3::text[], $4::text[], $5::int[]) s(project, prefix, documents)
			cross join generate_series(1, s.documents) n`,
			[]any{host, shapeActor, projects, prefixes, documents}},
		{"list the citing blocks", `
			create temporary table shape_blocks on commit drop as
			select a.id as artifact_id, a.ref_key || '#b' || b as node_id, 'b' || b as block_id, s.key,
			       b <= s.current as current,
			       (s.tuples - s.relations) / s.relations
			         + case when b <= (s.tuples - s.relations) % s.relations then 1 else 0 end as older
			from unnest($2::text[], $3::text[], $4::int[], $5::int[], $6::int[], $7::int[])
			     s(key, prefix, documents, relations, current, tuples)
			cross join generate_series(1, s.relations) b
			join artifacts a on a.issue_key = $1 and a.slug = s.prefix || ((b - 1) % s.documents + 1)`,
			[]any{host, keys, prefixes, documents, relations, current, tuples}},
		{"index the citing blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now() from shape_blocks`, nil},
		{"store the citing blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), $1::jsonb, 0 from shape_blocks`,
			[]any{shapeActor}},
		{"state the blocks' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'mentions', 'issue', key, now(), $1::jsonb, 0, asserted
			from (select node_id, key, t as turn, true as asserted
			      from shape_blocks cross join lateral generate_series(1, older) t
			      union all select node_id, key, 2147483647, current from shape_blocks) t
			order by turn, node_id`,
			[]any{shapeActor}},
		{"carry the current relations", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, 'issue', key, 'mentions', 1, 'block', node_id from shape_blocks where current`, nil},
		{"mention the issues from the citing documents", `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
			select 'artifact', a.id::text, 'issue', s.key, 0
			from unnest($2::text[], $3::text[], $4::int[]) s(key, prefix, mentions)
			cross join generate_series(1, s.mentions) n
			join artifacts a on a.issue_key = $1 and a.slug = s.prefix || n`,
			[]any{host, keys, prefixes, mentions}},
	}
	for _, item := range []struct {
		kind, column string
		revised      bool
	}{{"comment", "body", true}, {"message", "body", false}, {"ask", "question", true}} {
		var items []keyedItem
		for _, shape := range shapes {
			for _, cited := range cites(shape.Key, item.kind, shape.itemLinks(item.kind)) {
				items = append(items, keyedItem{key: shape.Key, citingItem: cited})
			}
		}
		all = append(all, itemSteps(host, item.kind, item.column, item.revised, items)...)
	}
	return all
}

func (s Shape) itemLinks(kind string) ItemLinks {
	switch kind {
	case "comment":
		return s.Comments
	case "message":
		return s.Messages
	default:
		return s.Asks
	}
}

type citingItem struct {
	text   string
	labels []string
	blocks int
}

type keyedItem struct {
	key string
	citingItem
}

type citing func(key, kind string, links ItemLinks) []citingItem

func citingItems(key, kind string, links ItemLinks) []citingItem {
	items := make([]citingItem, 0, links.Items)
	for number := 1; number <= links.Items; number++ {
		blocks := links.Links / links.Items
		if number <= links.Links%links.Items {
			blocks++
		}
		if blocks == 0 {
			items = append(items, citingItem{text: fmt.Sprintf("Shape %s %d for %s has no current citation.", kind, number, strings.ReplaceAll(key, "-", " "))})
			continue
		}
		lines := make([]string, blocks)
		for index := range lines {
			lines[index] = fmt.Sprintf("Shape %s %d cites dispatch://%s, citation %d.", kind, number, key, index+1)
		}
		item := citingItem{text: lines[0], blocks: blocks}
		if kind == "ask" {
			item.labels = lines[1:]
		} else {
			item.text = strings.Join(lines, "\n\n")
		}
		items = append(items, item)
	}
	return items
}

const itemCites = "Cites the shaped issue."

func oneCommentCitesNothing(key, kind string, links ItemLinks) []citingItem {
	items := citingItems(key, kind, links)
	if kind == "comment" && len(items) > 0 {
		items[0].text, items[0].labels = itemCites, nil
	}
	return items
}

func itemSteps(host, kind, column string, revised bool, items []keyedItem) []step {
	if len(items) == 0 {
		return nil
	}
	table, blocks, blockRefs := kind+"s", kind+"_blocks", kind+"_block_refs"
	revision, revisionValue := "", ""
	if revised {
		revision, revisionValue = ", changed_revision", ", 1"
	}
	made, listed := "shape_"+kind+"_items", "shape_"+kind+"_blocks"
	texts, keys, labels, counts := make([]string, 0, len(items)), make([]string, 0, len(items)), make([]string, 0, len(items)), make([]int, 0, len(items))
	for _, item := range items {
		texts, keys, counts = append(texts, item.text), append(keys, item.key), append(counts, item.blocks)
		options := make([]string, 0, len(item.labels))
		for _, label := range item.labels {
			options = append(options, fmt.Sprintf(`{"label": %q}`, label))
		}
		labels = append(labels, "["+strings.Join(options, ", ")+"]")
	}
	insert := `insert into ` + table + ` (issue_key, author, ` + column + `)
		select $1, $2::jsonb, t.cites from unnest($3::text[]) t(cites)`
	args := []any{host, shapeActor, texts, keys, counts}
	if kind == "ask" {
		insert = `insert into asks (issue_key, author, question, options)
			select $1, $2::jsonb, t.cites, t.options::jsonb from unnest($3::text[], $6::text[]) t(cites, options)`
		args = append(args, labels)
	}
	return []step{
		{"list the citing " + table, `
			create temporary table ` + made + ` on commit drop as
			select id, null::text as key, null::int as blocks from ` + table + ` limit 0`, nil},
		{"create the citing " + table, `
			with written as (` + insert + ` returning id, ` + column + `)
			insert into ` + made + ` (id, key, blocks)
			select w.id, t.key, t.blocks from written w
			join unnest($3::text[], $4::text[], $5::int[]) t(cites, key, blocks) on t.cites = w.` + column,
			args},
		{"mention the issues from the citing " + table, `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select '` + kind + `', id::text, 'issue', key from ` + made + ` where blocks > 0`, nil},
		{"list the citing " + table + "' blocks", `
			create temporary table ` + listed + ` on commit drop as
			select s.id, 'b' || b as block_id, '` + kind + `/' || s.id || '#b' || b as node_id,
			       case when s.blocks > 0 then b - 1 end as position, s.key
			from ` + made + ` s cross join lateral generate_series(1, greatest(s.blocks, 1)) b`, nil},
		{"index the citing " + table + "' blocks", `
			insert into ` + blocks + ` (` + kind + `_id, block_id, node_id, position, removed_at, type, text_sha256, excerpt, made_at, changed_at` + revision + `)
			select id, block_id, node_id, position, case when position is null then now() end, 'paragraph', 'sha', 'excerpt', now(), now()` +
			revisionValue + ` from ` + listed, nil},
		{"cite the issues from the citing " + table + "' blocks", `
			insert into ` + blockRefs + ` (` + kind + `_id, block_id, from_node, to_kind, to_id, kind)
			select id, block_id, node_id, 'issue', key, 'mentions' from ` + listed + ` where position is not null`, nil},
	}
}

func servedBytes(name string, number int, mime string, read VersionRead) []byte {
	seed := fnv.New64a()
	_, _ = fmt.Fprintf(seed, "%s/%d", name, number)
	random := rand.New(rand.NewPCG(seed.Sum64(), uint64(number)))
	if jsonMime(mime) {
		return gzipShaped(random, read.Bytes, read.GzipBytes)
	}
	body := make([]byte, read.Bytes)
	for index := range body {
		body[index] = byte(random.UintN(256))
	}
	return body
}

func jsonMime(mime string) bool {
	base, _, _ := strings.Cut(strings.ToLower(mime), ";")
	base = strings.TrimSpace(base)
	return base == "application/json" || strings.HasSuffix(base, "+json")
}

func gzipShaped(random *rand.Rand, size, target int64) []byte {
	const head, tail = `{"d":"`, `"}`
	if size < int64(len(head)+len(tail)) {
		return bytes.Repeat([]byte(" "), int(size))
	}
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	chars := size - int64(len(head)+len(tail))
	randomPart := make([]byte, chars)
	for index := range randomPart {
		randomPart[index] = letters[random.IntN(len(letters))]
	}
	build := func(random int64) []byte {
		body := make([]byte, 0, size)
		body = append(body, head...)
		body = append(body, randomPart[:random]...)
		body = append(body, bytes.Repeat([]byte("a"), int(chars-random))...)
		return append(body, tail...)
	}
	if target == 0 {
		return build(chars)
	}
	low, high := int64(0), chars
	best, bestDistance := build(chars), int64(-1)
	for low <= high {
		middle := (low + high) / 2
		candidate := build(middle)
		got := gzipSize(candidate)
		distance := got - target
		if distance < 0 {
			distance = -distance
		}
		if bestDistance < 0 || distance < bestDistance {
			best, bestDistance = candidate, distance
		}
		if distance*20 <= target {
			return candidate
		}
		if got < target {
			low = middle + 1
		} else {
			high = middle - 1
		}
	}
	return best
}

func gzipSize(body []byte) int64 {
	var out bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	_, _ = writer.Write(body)
	_ = writer.Close()
	return int64(out.Len())
}
