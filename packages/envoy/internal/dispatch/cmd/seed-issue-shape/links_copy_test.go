package seedissueshape

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/bits"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type linksRead struct {
	IssuesWithLinks int
	Rows            int
	Three           []rankedIssue
	Ahead           []int
	Histogram       map[int]int
}

type rankedIssue struct {
	Key   string `json:"key"`
	Links int    `json:"links"`
	Rank  int    `json:"rank"`
}

func readLinksRead(path string) (linksRead, error) {
	file, err := os.Open(path)
	if err != nil {
		return linksRead{}, fmt.Errorf("read the links read: %w", err)
	}
	defer func() { _ = file.Close() }()
	var read linksRead
	var ranked, spread bool
	decoder := json.NewDecoder(file)
	for {
		var line struct {
			Part            string         `json:"part"`
			IssuesWithLinks int            `json:"issues_with_links"`
			Rows            int            `json:"rows"`
			Three           []rankedIssue  `json:"three"`
			Ahead           []int          `json:"ahead"`
			Histogram       map[string]int `json:"histogram"`
		}
		switch err := decoder.Decode(&line); {
		case errors.Is(err, io.EOF):
			if !ranked || !spread {
				return linksRead{}, fmt.Errorf("the links read %s holds no line of links_by_rank or no line of links_spread", path)
			}
			if refusal := read.refusal(); refusal != "" {
				return linksRead{}, fmt.Errorf("the links read %s: %s", path, refusal)
			}
			return read, nil
		case err != nil:
			return linksRead{}, fmt.Errorf("decode the links read %s: %w", path, err)
		}
		switch line.Part {
		case "links_by_rank":
			if ranked {
				return linksRead{}, fmt.Errorf("the links read %s holds two lines of links_by_rank", path)
			}
			ranked = true
			read.IssuesWithLinks, read.Rows, read.Three = line.IssuesWithLinks, line.Rows, line.Three
		case "links_spread":
			if spread {
				return linksRead{}, fmt.Errorf("the links read %s holds two lines of links_spread", path)
			}
			spread = true
			read.Ahead, read.Histogram = line.Ahead, map[int]int{}
			for bucket, issues := range line.Histogram {
				k, err := strconv.Atoi(bucket)
				if err != nil {
					return linksRead{}, fmt.Errorf("the links read %s names the bucket %q, which is no number", path, bucket)
				}
				read.Histogram[k] = issues
			}
		}
	}
}

func (r linksRead) refusal() string {
	switch {
	case r.IssuesWithLinks < 0 || r.Rows < 0:
		return "issues_with_links or rows is below 0"
	case len(r.Three) == 0 || len(r.Three) > 3:
		return fmt.Sprintf("links_by_rank names %d issues, and the read names one to three", len(r.Three))
	}
	last := r.Three[len(r.Three)-1]
	for index, issue := range r.Three {
		switch {
		case !issueKeyPattern.MatchString(issue.Key):
			return fmt.Sprintf("links_by_rank names %q, which is no issue key", issue.Key)
		case issue.Links < 1 || issue.Rank < 1:
			return fmt.Sprintf("%s holds %d links at rank %d, and each of the three holds a link and a rank from 1", issue.Key, issue.Links, issue.Rank)
		case index < len(r.Three)-1 && issue.Rank >= last.Rank:
			return fmt.Sprintf("%s ranks %d, not ahead of the last of the three, %s at %d", issue.Key, issue.Rank, last.Key, last.Rank)
		}
	}
	if len(r.Ahead) != last.Rank-1 {
		return fmt.Sprintf("links_spread's ahead holds %d issues, and %s ranks %d", len(r.Ahead), last.Key, last.Rank)
	}
	for index, links := range r.Ahead {
		if links < last.Links || (index > 0 && links > r.Ahead[index-1]) {
			return fmt.Sprintf("links_spread's ahead is not the links of the issues ahead of %s, most first, at %d", last.Key, index+1)
		}
	}
	for bucket, issues := range r.Histogram {
		if bucket < 1 || bucket > 31 || issues < 0 {
			return fmt.Sprintf("links_spread's histogram holds %d issues in bucket %d", issues, bucket)
		}
	}
	return ""
}

const fillerProject = "AAA"

func shapeLinks(s Shape) int {
	return s.DocumentMentions + s.Comments.Items + s.Messages.Items + s.Asks.Items + s.CurrentRelations
}

func copyOfR7(shapes []Shape, read linksRead) ([]Shape, error) {
	copied := slices.Clone(shapes)
	indexes := map[string]int{}
	for index, shape := range copied {
		if shape.Key == "" {
			continue
		}
		if shape.project() == fillerProject || shape.sourcesProject() == fillerProject {
			return nil, fmt.Errorf("shape %d (%s) is of project %s, the filler's", index+1, shape.Key, fillerProject)
		}
		indexes[shape.Key] = index
	}
	three := map[int]bool{}
	threeRanks := map[int]bool{}
	least := math.MaxInt
	for _, issue := range read.Three {
		index, held := indexes[issue.Key]
		if !held {
			return nil, fmt.Errorf("the links read names %s, and no shape is of it", issue.Key)
		}
		want := issue.Links
		if issue.Rank <= len(read.Ahead) {
			want = max(want, read.Ahead[issue.Rank-1])
			threeRanks[issue.Rank] = true
		}
		if more := want - shapeLinks(copied[index]); more > 0 {
			copied[index].Comments.Items += more
			copied[index].Comments.Links += more
		}
		three[index] = true
		least = min(least, shapeLinks(copied[index]))
	}
	mix := shapes[indexes[read.Three[0].Key]]
	var own []int
	held, issues, rows := map[int]int{}, 0, 0
	top := slices.Max(append(slices.Collect(maps.Keys(read.Histogram)), 1))
	for index, shape := range copied {
		links := 0
		if shape.Key != "" {
			links = shapeLinks(shape)
		}
		if links == 0 {
			continue
		}
		held[bucketOf(links, top)]++
		issues, rows = issues+1, rows+links
		if !three[index] {
			own = append(own, links)
		}
	}
	slices.SortFunc(own, func(a, b int) int { return cmp.Compare(b, a) })
	var filler []int
	add := func(links int) {
		filler = append(filler, links)
		held[bucketOf(links, top)]++
		issues, rows = issues+1, rows+links
	}
	standing := 0
	for index, size := range read.Ahead {
		if threeRanks[index+1] {
			continue
		}
		if standing < len(own) && own[standing] >= size {
			standing++
			continue
		}
		add(size)
	}
	var raisable []int
	for _, bucket := range slices.Backward(slices.Sorted(maps.Keys(read.Histogram))) {
		lower := 1 << (bucket - 1)
		for range read.Histogram[bucket] - held[bucket] {
			add(lower)
			if bucket < top && 1<<bucket-1 < least {
				raisable = append(raisable, len(filler)-1)
			}
		}
	}
	for issues < read.IssuesWithLinks {
		add(1)
	}
	if deficit := read.Rows - rows; deficit > 0 {
		room := make([]int, len(raisable))
		total := 0
		for place, index := range raisable {
			room[place] = 1<<bucketOf(filler[index], top) - 1 - filler[index]
			total += room[place]
		}
		if total < deficit {
			return nil, fmt.Errorf("the copy holds %d rows, and its raisable issues room for %d more, short of the read's %d", rows, total, read.Rows)
		}
		given := 0
		for place, index := range raisable {
			more := int(int64(room[place]) * int64(deficit) / int64(total))
			filler[index] += more
			room[place] -= more
			given += more
		}
		for place, index := range raisable {
			if given == deficit {
				break
			}
			if room[place] > 0 {
				filler[index]++
				given++
			}
		}
	}
	slices.SortStableFunc(filler, func(a, b int) int { return cmp.Compare(b, a) })
	for number, links := range filler {
		shape, err := fillerShape(fillerProject+"-"+strconv.Itoa(number+1), links, mix)
		if err != nil {
			return nil, err
		}
		copied = append(copied, shape)
	}
	return copied, nil
}

func bucketOf(links, top int) int {
	return min(bits.Len(uint(links)), top)
}

func mixArms(shape Shape) map[string]int {
	return map[string]int{
		"comment_links": shape.Comments.Links, "block_tuples": shape.CurrentRelations,
		"message_links": shape.Messages.Links, "ask_links": shape.Asks.Links,
		"unheld_mentions": 0, "unnoded_block_refs": 0,
	}
}

func fillerShape(key string, links int, mix Shape) (Shape, error) {
	weights := []int{mix.Comments.Links, mix.CurrentRelations, mix.Messages.Links, mix.Asks.Links}
	arms, mixLinks := 0, shapeLinks(mix)
	for _, weight := range weights {
		arms += weight
	}
	if arms == 0 || mixLinks == 0 {
		return Shape{}, fmt.Errorf("the filler takes the mix of arms of %s, which holds no link", mix.Key)
	}
	start := roundDivide(links*arms, mixLinks)
	for step := 0; step <= 2*links+1; step++ {
		total := start + (step+1)/2*(1-2*(step%2))
		if total < 0 || total > 2*links {
			continue
		}
		counts := largestRemainder(total, weights)
		commentLinks, current, messageLinks, askLinks := counts[0], counts[1], counts[2], counts[3]
		items := []int{itemsOf(commentLinks, mix.Comments), itemsOf(messageLinks, mix.Messages), itemsOf(askLinks, mix.Asks)}
		bounds := [][2]int{{min(commentLinks, 1), commentLinks}, {min(messageLinks, 1), messageLinks}, {min(askLinks, 1), askLinks}}
		low, high := links-2*current, links-current
		if !itemsWithin(items, bounds, low, high) {
			continue
		}
		mentions := links - current - items[0] - items[1] - items[2]
		relations, tuples, documents := current, current, 0
		if current > 0 {
			relations = max(current, roundDivide(current*mix.BlockRelations, mix.CurrentRelations))
			tuples = max(relations, roundDivide(current*mix.TupleRows, mix.CurrentRelations))
			documents = min(relations, max(mentions, 1, roundDivide(current*mix.CitingDocuments, mix.CurrentRelations)))
		}
		return Shape{
			Source: "the filler of the copy of R7", Key: key, SourcesProject: fillerProject,
			CitingDocuments: documents, BlockRelations: relations, CurrentRelations: current, TupleRows: tuples,
			DocumentMentions: mentions,
			Comments:         ItemLinks{Items: items[0], Links: commentLinks},
			Messages:         ItemLinks{Items: items[1], Links: messageLinks},
			Asks:             ItemLinks{Items: items[2], Links: askLinks},
			filler:           true,
		}, nil
	}
	return Shape{}, fmt.Errorf("no mix of arms of %s holds %d links", mix.Key, links)
}

func itemsOf(links int, mix ItemLinks) int {
	if links == 0 || mix.Links == 0 {
		return links
	}
	return min(max(roundDivide(links*mix.Items, mix.Links), 1), links)
}

func itemsWithin(items []int, bounds [][2]int, low, high int) bool {
	sum := items[0] + items[1] + items[2]
	for index := range items {
		switch {
		case sum < low:
			more := min(low-sum, bounds[index][1]-items[index])
			items[index], sum = items[index]+more, sum+more
		case sum > high:
			fewer := min(sum-high, items[index]-bounds[index][0])
			items[index], sum = items[index]-fewer, sum-fewer
		}
	}
	return sum >= low && sum <= high
}

func largestRemainder(total int, weights []int) []int {
	sum := 0
	for _, weight := range weights {
		sum += weight
	}
	parts, remainders := make([]int, len(weights)), make([]int, len(weights))
	given := 0
	for index, weight := range weights {
		parts[index], remainders[index] = total*weight/sum, total*weight%sum
		given += parts[index]
	}
	for ; given < total; given++ {
		largest := 0
		for index := range remainders {
			if remainders[index] > remainders[largest] {
				largest = index
			}
		}
		parts[largest]++
		remainders[largest] = -1
	}
	return parts
}

func roundDivide(a, b int) int { return (2*a + b) / (2 * b) }

const fillerChunkLinks = 10_000

func (s *seeder) writeFiller(ctx context.Context, filler []Shape) error {
	for start := 0; start < len(filler); {
		end, links := start, 0
		for end < len(filler) && (end == start || links+shapeLinks(filler[end]) <= fillerChunkLinks) {
			links += shapeLinks(filler[end])
			end++
		}
		chunk := filler[start:end]
		if err := s.inTransaction(ctx, func(tx pgx.Tx) error {
			first, err := allocate(ctx, tx, fillerProject, 1)
			if err != nil {
				return err
			}
			host := *s.newIssue(fillerProject+"-"+strconv.Itoa(first), s.now)
			host.title = "Sources citing the filler"
			if err := s.writeIssues(ctx, tx, []seedIssue{host}); err != nil {
				return err
			}
			if s.bare {
				return writeBareFiller(ctx, tx, host.key, chunk)
			}
			return s.writeSources(ctx, tx, host.key, chunk)
		}); err != nil {
			return fmt.Errorf("the filler's issues %s to %s: %w", chunk[0].Key, chunk[len(chunk)-1].Key, err)
		}
		s.written.Filler, s.written.FillerLinks = s.written.Filler+len(chunk), s.written.FillerLinks+links
		start = end
	}
	return nil
}

func writeBareFiller(ctx context.Context, tx pgx.Tx, host string, filler []Shape) error {
	var keys, texts []string
	for _, shape := range filler {
		for number := range shapeLinks(shape) {
			keys, texts = append(keys, shape.Key), append(texts, fmt.Sprintf("Bare link %d of %s.", number+1, shape.Key))
		}
	}
	if _, err := tx.Exec(ctx, `
		with written as (insert into comments (issue_key, author, body) select $1, $2::jsonb, t from unnest($3::text[]) t returning id, body)
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'comment', w.id::text, 'issue', t.key from written w join unnest($3::text[], $4::text[]) t(body, key) on t.body = w.body`,
		host, shapeActor, texts, keys); err != nil {
		return fmt.Errorf("write the filler's links as bare refs rows: %w", err)
	}
	return nil
}

type fillerRecord struct {
	Key   string         `json:"key"`
	Links int            `json:"links"`
	Arms  map[string]int `json:"arms"`
}

func fillerRecords(shapes []Shape) []fillerRecord {
	records := []fillerRecord{}
	for _, shape := range shapes {
		if shape.filler {
			records = append(records, fillerRecord{Key: shape.Key, Links: shapeLinks(shape), Arms: mixArms(shape)})
		}
	}
	return records
}

func fillerMismatches(ctx context.Context, q queryer, shapes []Shape) ([]string, error) {
	var keys []string
	var mentions, carried, comments, messages, asks []int
	for _, shape := range shapes {
		if !shape.filler {
			continue
		}
		keys, carried = append(keys, shape.Key), append(carried, shape.CurrentRelations)
		mentions = append(mentions, shape.DocumentMentions+shape.Comments.Items+shape.Messages.Items+shape.Asks.Items)
		comments, messages, asks = append(comments, shape.Comments.Links), append(messages, shape.Messages.Links), append(asks, shape.Asks.Links)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select * from (
			select p.key, p.mentions, p.carried, p.comments, p.messages, p.asks,
			       (select count(*) from refs r where r.to_kind = 'issue' and r.to_id = p.key) as got_mentions,
			       (select count(*) from block_refs b where b.to_kind = 'issue' and b.to_id = p.key and b.node_kind = 'block') as got_carried,
			       (`+strings.ReplaceAll(itemLinkCount("comment"), "$1", "p.key")+`) as got_comments,
			       (`+strings.ReplaceAll(itemLinkCount("message"), "$1", "p.key")+`) as got_messages,
			       (`+strings.ReplaceAll(itemLinkCount("ask"), "$1", "p.key")+`) as got_asks
			from unnest($1::text[], $2::int[], $3::int[], $4::int[], $5::int[], $6::int[]) p(key, mentions, carried, comments, messages, asks)
		) c
		where (mentions, carried, comments, messages, asks) <> (got_mentions, got_carried, got_comments, got_messages, got_asks)
		order by key`, keys, mentions, carried, comments, messages, asks)
	if err != nil {
		return nil, fmt.Errorf("read the filler back: %w", err)
	}
	type differing struct {
		Key                                                        string
		Mentions, Carried, Comments, Messages, Asks                int
		GotMentions, GotCarried, GotComments, GotMessages, GotAsks int64
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[differing])
	if err != nil {
		return nil, fmt.Errorf("read the filler back: %w", err)
	}
	var lines []string
	for index, d := range found {
		if index == reportedIssues {
			lines = append(lines, fmt.Sprintf("filler: %d more issues differ from their shapes", len(found)-reportedIssues))
			break
		}
		lines = append(lines, fmt.Sprintf("filler %s: mentions %d, carried relations %d, comment, message and ask links %d, %d, %d; its shape gives %d, %d, %d, %d, %d",
			d.Key, d.GotMentions, d.GotCarried, d.GotComments, d.GotMessages, d.GotAsks, d.Mentions, d.Carried, d.Comments, d.Messages, d.Asks))
	}
	return lines, nil
}

var linkArms = []string{"comment_links", "block_tuples", "message_links", "ask_links", "unheld_mentions", "unnoded_block_refs"}

const mixPoints = 2.0

func armsOffMix(arms, mix map[string]int) []string {
	total, mixTotal := 0, 0
	for _, arm := range linkArms {
		total, mixTotal = total+arms[arm], mixTotal+mix[arm]
	}
	var off []string
	for _, arm := range linkArms {
		share := float64(mix[arm]) / float64(mixTotal)
		if math.Abs(float64(arms[arm])-share*float64(total)) < 1 ||
			(total > 0 && math.Abs(float64(arms[arm])/float64(total)-share)*100 <= mixPoints) {
			continue
		}
		off = append(off, fmt.Sprintf("%s is %d of %d, and the mix gives it %.2f%%", arm, arms[arm], total, share*100))
	}
	return off
}

var fillerArmsStatement = `
	select k.key,
	       (select count(*) from refs r where r.to_kind = 'issue' and r.to_id = k.key and not (r.kind = 'mentions' and (
	           (r.from_kind = 'artifact' and exists (select 1 from block_refs b
	               where b.to_kind = r.to_kind and b.to_id = r.to_id and b.artifact_id::text = r.from_id))
	           or (r.from_kind = 'comment' and exists (select 1 from comment_block_refs b
	               where b.to_kind = r.to_kind and b.to_id = r.to_id and b.comment_id::text = r.from_id))
	           or (r.from_kind = 'message' and exists (select 1 from message_block_refs b
	               where b.to_kind = r.to_kind and b.to_id = r.to_id and b.message_id::text = r.from_id))
	           or (r.from_kind = 'ask' and exists (select 1 from ask_block_refs b
	               where b.to_kind = r.to_kind and b.to_id = r.to_id and b.ask_id::text = r.from_id))))) as unheld_mentions,
	       (select count(*) from block_refs r where r.to_kind = 'issue' and r.to_id = k.key and r.node_kind is null) as unnoded_block_refs,
	       (select count(*) from (
	           select distinct on (gt.from_id, gt.kind) gt.from_id, gt.kind, gt.asserted from graph_tuples gt
	           where gt.to_kind = 'issue' and gt.to_id = k.key and gt.from_kind = 'block' and gt.kind <> 'in_document' and gt.kind <> 'part_of'
	           order by gt.from_id, gt.kind, gt.seq desc) c
	        where c.asserted
	          and exists (select 1 from block_refs p where p.node_kind = 'block' and p.node_address = c.from_id and p.kind = c.kind
	                      and p.to_kind = 'issue' and p.to_id = k.key)
	          and exists (select 1 from graph_nodes live where live.kind = 'block' and live.id = c.from_id and live.state <> 'gone')) as block_tuples,
	       (` + strings.ReplaceAll(itemLinkCount("comment"), "$1", "k.key") + `) as comment_links,
	       (` + strings.ReplaceAll(itemLinkCount("message"), "$1", "k.key") + `) as message_links,
	       (` + strings.ReplaceAll(itemLinkCount("ask"), "$1", "k.key") + `) as ask_links
	from unnest($1::text[]) k(key)
	order by k.key`

func readArms(ctx context.Context, q queryer, keys []string) (map[string]map[string]int, error) {
	rows, err := q.Query(ctx, fillerArmsStatement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the arms of %v: %w", keys, err)
	}
	defer rows.Close()
	arms := map[string]map[string]int{}
	for rows.Next() {
		var key string
		var unheld, unnoded, tuples, comments, messages, asks int
		if err := rows.Scan(&key, &unheld, &unnoded, &tuples, &comments, &messages, &asks); err != nil {
			return nil, err
		}
		arms[key] = map[string]int{"unheld_mentions": unheld, "unnoded_block_refs": unnoded, "block_tuples": tuples,
			"comment_links": comments, "message_links": messages, "ask_links": asks}
	}
	return arms, rows.Err()
}

type rankedLinks struct {
	keys  []string
	links []int
}

func readRankedLinks(ctx context.Context, q queryer) (rankedLinks, error) {
	rows, err := q.Query(ctx, `
		with links (key, n) as (
			select l.to_id, count(*) from (
				select r.to_id from refs r where r.to_kind = 'issue'
				union all
				select b.to_id from block_refs b where b.to_kind = 'issue'
			) l (to_id) group by l.to_id
		)
		select i.key, links.n::int from issues i join links on links.key = i.key`)
	if err != nil {
		return rankedLinks{}, fmt.Errorf("read each issue's links: %w", err)
	}
	type issueLinks struct {
		Key   string
		Links int
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issueLinks])
	if err != nil {
		return rankedLinks{}, fmt.Errorf("read each issue's links: %w", err)
	}
	slices.SortFunc(found, func(a, b issueLinks) int { return cmp.Or(cmp.Compare(b.Links, a.Links), strings.Compare(a.Key, b.Key)) })
	var ranked rankedLinks
	for _, issue := range found {
		ranked.keys, ranked.links = append(ranked.keys, issue.Key), append(ranked.links, issue.Links)
	}
	return ranked, nil
}

func rankedOfShapes(shapes []Shape) rankedLinks {
	ordered := slices.Clone(shapes)
	ordered = slices.DeleteFunc(ordered, func(s Shape) bool { return s.Key == "" || shapeLinks(s) == 0 })
	slices.SortFunc(ordered, func(a, b Shape) int {
		return cmp.Or(cmp.Compare(shapeLinks(b), shapeLinks(a)), strings.Compare(a.Key, b.Key))
	})
	var ranked rankedLinks
	for _, shape := range ordered {
		ranked.keys, ranked.links = append(ranked.keys, shape.Key), append(ranked.links, shapeLinks(shape))
	}
	return ranked
}

func shortOfRead(ranked rankedLinks, read linksRead) []string {
	var short []string
	rows := 0
	for _, links := range ranked.links {
		rows += links
	}
	if len(ranked.keys) < read.IssuesWithLinks {
		short = append(short, fmt.Sprintf("the copy holds %d issues with links, and the read %d", len(ranked.keys), read.IssuesWithLinks))
	}
	if rows < read.Rows {
		short = append(short, fmt.Sprintf("the copy holds %d rows of refs and block_refs, and the read %d", rows, read.Rows))
	}
	for _, issue := range read.Three {
		rank := slices.Index(ranked.keys, issue.Key) + 1
		want := issue.Links
		if issue.Rank <= len(read.Ahead) {
			want = max(want, read.Ahead[issue.Rank-1])
		}
		switch {
		case rank == 0:
			short = append(short, fmt.Sprintf("%s holds no link, and the read %d", issue.Key, want))
		case ranked.links[rank-1] < want:
			short = append(short, fmt.Sprintf("%s holds %d links, and the read %d", issue.Key, ranked.links[rank-1], want))
		}
		if rank != 0 && rank < issue.Rank {
			short = append(short, fmt.Sprintf("%s ranks %d in the fill's order, nearer the front than the read's %d", issue.Key, rank, issue.Rank))
		}
	}
	last := read.Three[len(read.Three)-1]
	if rank := slices.Index(ranked.keys, last.Key) + 1; rank > 0 {
		ahead, wantAhead := 0, 0
		for _, links := range ranked.links[:rank-1] {
			ahead += links
		}
		for _, links := range read.Ahead {
			wantAhead += links
		}
		if ahead < wantAhead {
			short = append(short, fmt.Sprintf("the issues ahead of %s hold %d links, and the read's %d", last.Key, ahead, wantAhead))
		}
	}
	return short
}

const fillerDraw = 10

func drawnFiller(shapes []Shape, seed uint64) []Shape {
	var filler []Shape
	for _, shape := range shapes {
		if shape.filler {
			filler = append(filler, shape)
		}
	}
	random := rand.New(rand.NewPCG(seed, seed))
	random.Shuffle(len(filler), func(i, j int) { filler[i], filler[j] = filler[j], filler[i] })
	return filler[:min(fillerDraw, len(filler))]
}

func fillerArmsOff(ctx context.Context, q queryer, drawn []Shape, mix map[string]int) ([]string, error) {
	keys := make([]string, 0, len(drawn))
	for _, shape := range drawn {
		keys = append(keys, shape.Key)
	}
	read, err := readArms(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	var off []string
	for _, shape := range drawn {
		arms, want := read[shape.Key], mixArms(shape)
		total, wantTotal := 0, 0
		for _, arm := range linkArms {
			total, wantTotal = total+arms[arm], wantTotal+want[arm]
		}
		if total != wantTotal {
			off = append(off, fmt.Sprintf("filler %s: its arms total %d, and the seed wrote %d", shape.Key, total, wantTotal))
		}
		for _, line := range armsOffMix(arms, mix) {
			off = append(off, fmt.Sprintf("filler %s: %s", shape.Key, line))
		}
	}
	return off, nil
}

func smallRead() linksRead {
	return linksRead{
		IssuesWithLinks: 5, Rows: 40,
		Three:     []rankedIssue{{Key: "PRJA-1", Links: 12, Rank: 1}, {Key: "PRJB-1", Links: 10, Rank: 2}, {Key: "PRJC-1", Links: 9, Rank: 3}},
		Ahead:     []int{12, 10},
		Histogram: map[int]int{4: 3, 3: 2},
	}
}

func smallCensus() []Shape {
	return []Shape{
		{Source: "the small read's first issue", Key: "PRJA-1", CitingDocuments: 2, BlockRelations: 5, CurrentRelations: 4, TupleRows: 6,
			DocumentMentions: 2, Comments: ItemLinks{Items: 4, Links: 5}, Messages: ItemLinks{Items: 1, Links: 1}, Asks: ItemLinks{Items: 1, Links: 2}},
		{Source: "the small read's second issue", Key: "PRJB-1", CitingDocuments: 1, BlockRelations: 4, CurrentRelations: 3, TupleRows: 4,
			DocumentMentions: 1, Comments: ItemLinks{Items: 4, Links: 4}, Messages: ItemLinks{Items: 1, Links: 1}, Asks: ItemLinks{Items: 1, Links: 1}},
		{Source: "the small read's third issue", Key: "PRJC-1", CitingDocuments: 1, BlockRelations: 3, CurrentRelations: 3, TupleRows: 3,
			DocumentMentions: 1, Comments: ItemLinks{Items: 4, Links: 5}, Asks: ItemLinks{Items: 1, Links: 1}},
	}
}

func productionRead() linksRead {
	return linksRead{
		IssuesWithLinks: 25550, Rows: 3364761,
		Three: []rankedIssue{{Key: "PRJA-1", Links: 9336, Rank: 18}, {Key: "PRJB-1", Links: 7865, Rank: 28}, {Key: "PRJC-1", Links: 5871, Rank: 40}},
		Ahead: []int{34995, 31196, 24535, 22976, 19288, 18456, 18277, 17539, 15869, 15520, 13302, 13219, 11514, 10636, 10119, 9817, 9751,
			9337, 9300, 9212, 8937, 8896, 8830, 8761, 8713, 8436, 8392, 7866, 7848, 7813, 7591, 7580, 7425, 7257, 7234, 6500, 6494, 6205, 5961},
		Histogram: map[int]int{1: 359, 2: 2457, 3: 3924, 4: 3555, 5: 3599, 6: 4022, 7: 3066, 8: 2007, 9: 1341, 10: 714, 11: 313,
			12: 121, 13: 45, 14: 19, 15: 7, 16: 1},
	}
}

func productionThree() []Shape {
	return []Shape{
		{Key: "PRJA-1", CitingDocuments: 1445, BlockRelations: 6608, CurrentRelations: 4036, TupleRows: 9168, DocumentMentions: 1371,
			Comments: ItemLinks{Items: 3705, Links: 4518}, Messages: ItemLinks{Items: 136, Links: 150}, Asks: ItemLinks{Items: 88, Links: 120}},
		{Key: "PRJB-1", CitingDocuments: 946, BlockRelations: 6407, CurrentRelations: 3395, TupleRows: 9420, DocumentMentions: 909,
			Comments: ItemLinks{Items: 3466, Links: 4437}, Messages: ItemLinks{Items: 64, Links: 68}, Asks: ItemLinks{Items: 31, Links: 40}},
		{Key: "PRJC-1", CitingDocuments: 804, BlockRelations: 3031, CurrentRelations: 1909, TupleRows: 4147, DocumentMentions: 749,
			Comments: ItemLinks{Items: 3124, Links: 3625}, Messages: ItemLinks{Items: 45, Links: 45}, Asks: ItemLinks{Items: 44, Links: 66}},
	}
}

func checkTheCopyOfR7(t *testing.T) {
	production, err := copyOfR7(productionThree(), productionRead())
	if err != nil {
		t.Fatalf("the copy of production's read: %v", err)
	}
	planned := rankedOfShapes(production)
	if short := shortOfRead(planned, productionRead()); len(short) > 0 {
		t.Errorf("the copy of production's read plans short of it: %q", short)
	}
	productionMix := mixArms(productionThree()[0])
	fillers := 0
	for _, shape := range production {
		if !shape.filler {
			continue
		}
		fillers++
		if refusal := shape.refusal(); refusal != "" {
			t.Errorf("the filler issue %s is refused: %s", shape.Key, refusal)
		}
		if off := armsOffMix(mixArms(shape), productionMix); len(off) > 0 {
			t.Errorf("the filler issue %s of %d links lies off the mix: %q", shape.Key, shapeLinks(shape), off)
		}
	}
	rows, ranks := 0, []int{}
	for _, links := range planned.links {
		rows += links
	}
	for _, issue := range productionRead().Three {
		ranks = append(ranks, slices.Index(planned.keys, issue.Key)+1)
	}
	t.Logf("the copy of production's read plans %d filler issues: %d issues with links, %d rows, the three at ranks %v",
		fillers, len(planned.keys), rows, ranks)

	read := smallRead()
	copied, err := copyOfR7(smallCensus(), read)
	if err != nil {
		t.Fatal(err)
	}
	mix := mixArms(smallCensus()[0])
	seed := uint64(time.Now().UnixNano())
	t.Logf("the draw of filler issues takes the seed %d", seed)
	for _, bare := range []bool{false, true} {
		database := storetest.Open(t)
		report, err := seedFiller(t.Context(), database, copied, bare)
		if err != nil {
			t.Fatal(err)
		}
		ranked, err := readRankedLinks(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		short := shortOfRead(ranked, read)
		off, err := fillerArmsOff(t.Context(), database.Pool, drawnFiller(copied, seed), mix)
		if err != nil {
			t.Fatal(err)
		}
		if !bare {
			for _, mismatch := range report.Mismatches {
				t.Errorf("read back: %s", mismatch)
			}
			for _, line := range short {
				t.Errorf("the copy of the small read: %s", line)
			}
			for _, line := range off {
				t.Errorf("the copy of the small read: %s", line)
			}
			t.Logf("the copy of the small read ranks %v at %v links", ranked.keys, ranked.links)
			continue
		}
		if len(short) > 0 {
			t.Errorf("the control's bare filler falls short of the read, so its arms are not all it changes: %q", short)
		}
		if len(off) == 0 {
			t.Error("the control writes the filler as bare refs rows, every link an unheld mention, and its drawn issues lie on the mix: this check cannot tell a filler in the mix of arms from one in none")
		}
	}
}

func seedFiller(ctx context.Context, database *store.Store, shapes []Shape, bare bool) (Report, error) {
	seeder := newSeeder(database, nil)
	seeder.bare = bare
	return seeder.report(ctx, shapes, time.Now())
}
