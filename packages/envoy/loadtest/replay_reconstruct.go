package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type reconstruction struct {
	State         replayState
	Window        []replayEvent
	CreatedBefore map[string][]string
	Origins       map[string]servedActorOrigin
}

const deletedPostBody = "A post its author deleted since: the replay writes this text in its place."

func loggedBody(body string, deletedAt *time.Time) string {
	if deletedAt != nil {
		return deletedPostBody
	}
	return body
}

var commentStates = map[string]bool{
	evCommentCreated: true, evCommentEdited: true, evCommentResolved: true,
	evCommentReopened: true, evCommentAnchorRefreshed: true,
}

func buildState(project string, at, until time.Time, logs []issueLog, subset bool) (*reconstruction, error) {
	rec := &reconstruction{
		State:         replayState{Project: project, At: at, Until: until},
		CreatedBefore: map[string][]string{},
		Origins:       map[string]servedActorOrigin{},
	}
	originAt := map[string]time.Time{}
	byNumber := map[int]replayIssue{}
	maxNumber := 0
	for _, lg := range logs {
		is, window, err := replayIssueAt(lg, at, until, rec)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", lg.Key, err)
		}
		rec.Window = append(rec.Window, window...)
		for _, ev := range lg.Events {
			if ev.Actor.Kind == "session" && ev.Actor.Origin != nil && ev.CreatedAt.Before(until) &&
				!ev.CreatedAt.Before(originAt[ev.Actor.ID]) {
				rec.Origins[ev.Actor.ID], originAt[ev.Actor.ID] = *ev.Actor.Origin, ev.CreatedAt
			}
		}
		if is.Exists {
			byNumber[is.Number] = is
			maxNumber = max(maxNumber, is.Number)
		}
	}
	if subset {
		for _, lg := range logs {
			if is, ok := byNumber[lg.Number]; ok {
				rec.State.Issues = append(rec.State.Issues, is)
			}
		}
	} else {
		for n := 1; n <= maxNumber; n++ {
			is, ok := byNumber[n]
			if !ok {
				is = replayIssue{servedIssue: servedIssue{Key: fmt.Sprintf("%s-%d", project, n), Number: n}}
			}
			rec.State.Issues = append(rec.State.Issues, is)
		}
	}
	sort.SliceStable(rec.Window, func(i, j int) bool {
		a, b := rec.Window[i], rec.Window[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
	return rec, nil
}

func replayIssueAt(lg issueLog, at, until time.Time, rec *reconstruction) (replayIssue, []replayEvent, error) {
	is := replayIssue{servedIssue: servedIssue{Key: lg.Key, Number: lg.Number}}
	var window []replayEvent
	comments := map[string]int{}
	replyTo := map[string]string{}
	threadRoot := map[string]string{}
	asks := map[string]int{}
	var askList []replayAsk
	for _, ev := range lg.Events {
		if commentStates[ev.Type] && ev.CreatedAt.Before(until) {
			var c servedCommentEventPayload
			if err := decodePayload(ev, &c); err != nil {
				return is, nil, err
			}
			if ev.Type == evCommentCreated {
				if c.ReplyTo != nil {
					replyTo[c.ID] = *c.ReplyTo
				}
				if c.ThreadRootID != "" {
					threadRoot[c.ID] = c.ThreadRootID
				}
			}
		}
		if !ev.CreatedAt.Before(at) {
			if ev.CreatedAt.Before(until) {
				window = append(window, ev)
			}
			continue
		}
		switch {
		case ev.Type == evIssueCreated || ev.Type == evIssueUpdated || ev.Type == evIssueClosed:
			var w servedIssueEventPayload
			if err := decodePayload(ev, &w); err != nil {
				return is, nil, err
			}
			is.servedIssue, is.Exists = w.servedIssue, true
			is.Key, is.Number = lg.Key, lg.Number
		case ev.Type == evIssueClaimed || ev.Type == evIssueReleased:
			var w servedIssueClaimEventPayload
			if err := decodePayload(ev, &w); err != nil {
				return is, nil, err
			}
			is.Claim = w.Claim
			if w.Status != "" {
				is.Status = w.Status
			}
		case commentStates[ev.Type]:
			var c servedCommentEventPayload
			if err := decodePayload(ev, &c); err != nil {
				return is, nil, err
			}
			i, ok := comments[c.ID]
			if !ok {
				if ev.Type != evCommentCreated {
					continue
				}
				comments[c.ID] = len(is.Comments)
				is.Comments = append(is.Comments, replayComment{Actor: ev.Actor})
				i = len(is.Comments) - 1
			}
			cm := &is.Comments[i]
			cm.servedComment, cm.Open = c.servedComment, !c.Resolved
			cm.Body = loggedBody(c.Body, c.DeletedAt)
			if !c.Resolved {
				cm.ResolvedAt, cm.ResolvedBy = nil, nil
			}
		case strings.HasPrefix(ev.Type, evPrefixAsk):
			var a servedAskEventPayload
			if err := decodePayload(ev, &a); err != nil {
				return is, nil, err
			}
			if a.ID == "" || a.State == "" {
				continue
			}
			if i, ok := asks[a.ID]; ok {
				askList[i] = replayAsk{servedAsk: a.servedAsk}
			} else {
				asks[a.ID] = len(askList)
				askList = append(askList, replayAsk{servedAsk: a.servedAsk})
			}
		case ev.Type == evArtifactCreated:
			var p artifactCreatedPayload
			if err := decodePayload(ev, &p); err != nil {
				return is, nil, err
			}
			rec.CreatedBefore[lg.Key] = append(rec.CreatedBefore[lg.Key], p.Artifact.ID)
		}
	}
	if !is.Exists {
		return replayIssue{servedIssue: servedIssue{Key: lg.Key, Number: lg.Number}}, window, nil
	}
	for _, a := range askList {
		if a.State == "open" || a.State == "answered" || (a.State == "resolved" && a.BlockID != nil && a.Resolution != nil) {
			is.Asks = append(is.Asks, a)
		}
	}
	root := func(id string) string {
		if r, ok := threadRoot[id]; ok {
			return r
		}
		cur, seen := id, map[string]bool{}
		for {
			next, ok := replyTo[cur]
			if !ok || seen[next] {
				return cur
			}
			seen[cur] = true
			cur = next
		}
	}
	refs := map[string]bool{}
	for _, ev := range window {
		if !commentStates[ev.Type] && ev.Type != evCommentDeleted {
			continue
		}
		var c servedCommentEventPayload
		if err := decodePayload(ev, &c); err != nil {
			return is, nil, err
		}
		switch ev.Type {
		case evCommentCreated:
			if c.ReplyTo != nil {
				refs[*c.ReplyTo] = true
				refs[root(c.ID)] = true
			}
		case evCommentDeleted:
			refs[c.ID] = true
			refs[root(c.ID)] = true
		default:
			refs[c.ID] = true
		}
	}
	for i := range is.Comments {
		c := &is.Comments[i]
		if c.ReplyTo != nil {
			r := root(c.ID)
			c.ThreadRootID = &r
		}
		c.WindowRefs = refs[c.ID]
	}
	return is, window, nil
}

func attachArtifacts(st *replayState, listings map[string][]servedArtifact, createdBefore map[string][]string, at time.Time) int {
	unlisted := 0
	for i := range st.Issues {
		is := &st.Issues[i]
		if !is.Exists {
			continue
		}
		listedIDs := map[string]bool{}
		for _, la := range listings[is.Key] {
			listedIDs[la.ID] = true
			v, ok := versionAt(la.Versions, at)
			if !ok || !la.CreatedAt.Before(at) {
				continue
			}
			a := replayArtifact{servedArtifact: la, Version: v.Number, Size: v.Size, MIME: v.MIME,
				VersionSizes: versionSizes(la.Versions, v.Number)}
			a.Versions = nil
			is.Artifacts = append(is.Artifacts, a)
		}
		for _, id := range createdBefore[is.Key] {
			if !listedIDs[id] {
				unlisted++
			}
		}
	}
	return unlisted
}

func createdDocIDs(window []replayEvent) []string {
	var ids []string
	seen := map[string]bool{}
	for _, ev := range window {
		if ev.Type != evArtifactCreated {
			continue
		}
		var p artifactCreatedPayload
		if decodePayload(ev, &p) != nil || p.Artifact.Kind != "doc" || seen[p.Artifact.ID] {
			continue
		}
		seen[p.Artifact.ID] = true
		ids = append(ids, p.Artifact.ID)
	}
	return ids
}

type createdSpec struct {
	Key string
	ID  string
}

func (f *replayFetcher) createdSpecs(ctx context.Context, window []replayEvent) ([]createdSpec, error) {
	var specs []createdSpec
	seen := map[string]bool{}
	for _, ev := range window {
		if ev.Type != evIssueCreated {
			continue
		}
		var p servedIssueEventPayload
		_ = decodePayload(ev, &p)
		key := p.Key
		if ev.IssueKey != nil {
			key = *ev.IssueKey
		}
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		specs = append(specs, createdSpec{Key: key, ID: p.PrimaryArtifactID})
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(f.conc)
	for i := range specs {
		if specs[i].ID != "" {
			continue
		}
		g.Go(func() error {
			k := specs[i].Key
			body, ok, err := f.cachedOrUnavailable(gctx, filepath.Join("artifacts", k+".json"), "/api/v1/issues/{key}/artifacts",
				"/api/v1/issues/"+url.PathEscape(k)+"/artifacts")
			if err != nil || !ok {
				return err
			}
			var listing []servedArtifact
			if err := json.Unmarshal(body, &listing); err != nil {
				return fmt.Errorf("%s artifacts: %w", k, err)
			}
			for _, la := range listing {
				if la.Primary {
					specs[i].ID = la.ID
					break
				}
			}
			return nil
		})
	}
	return specs, g.Wait()
}

func buildRoster(st replayState, window []replayEvent, origins map[string]servedActorOrigin) []replayRosterEntry {
	var out []replayRosterEntry
	seen := map[string]bool{}
	add := func(id, source string, origin *servedActorOrigin) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		e := replayRosterEntry{SessionID: id, Source: source}
		o, ok := origins[id]
		if origin != nil {
			o, ok = *origin, true
		}
		if ok {
			e.SessionTitle, e.Machine, e.Cwd = o.SessionTitle, o.Machine, o.Cwd
		}
		out = append(out, e)
	}
	for _, is := range st.Issues {
		if is.Claim != nil && is.Claim.Actor.Kind == "session" {
			add(is.Claim.Actor.ID, "claim", is.Claim.Actor.Origin)
		}
	}
	for _, is := range st.Issues {
		if is.Route != nil && strings.HasPrefix(*is.Route, "session:") {
			add(strings.TrimPrefix(*is.Route, "session:"), "route", nil)
		}
	}
	for _, ev := range window {
		if ev.Actor.Kind == "session" {
			add(ev.Actor.ID, "window", ev.Actor.Origin)
		}
	}
	return out
}

func countExisting(issues []replayIssue) int {
	n := 0
	for _, is := range issues {
		if is.Exists {
			n++
		}
	}
	return n
}

func stateCounts(st replayState, window []replayEvent) replayCounts {
	c := replayCounts{WindowEvents: len(window), WindowByType: map[string]int{}}
	openRoots := map[string]int{}
	docs := map[string]bool{}
	for _, is := range st.Issues {
		if !is.Exists {
			c.Placeholders++
			continue
		}
		c.Issues++
		for _, a := range is.Artifacts {
			if a.Kind == "doc" {
				c.Documents++
				docs[a.ID] = true
			} else {
				c.Files++
			}
		}
		for _, cm := range is.Comments {
			if cm.DeletedAt != nil && cm.DeletedAt.Before(st.At) {
				c.CommentsDeleted++
			}
			if !cm.Open {
				c.CommentsResolved++
				continue
			}
			c.CommentsOpen++
			if cm.Anchor != nil {
				c.AnchoredOpen++
				if cm.ReplyTo == nil {
					openRoots[cm.Anchor.ArtifactID]++
				}
			}
		}
		for _, a := range is.Asks {
			if a.State == "resolved" {
				c.AsksResolvedBlocks++
			} else {
				c.AsksOpen++
			}
		}
	}
	written := map[string]bool{}
	for _, ev := range window {
		c.WindowByType[ev.Type]++
		switch ev.Type {
		case evCommentCreated:
			var p servedCommentEventPayload
			if decodePayload(ev, &p) == nil && p.Anchor != nil && docs[p.Anchor.ArtifactID] {
				written[p.Anchor.ArtifactID] = true
			}
		case evArtifactVersion:
			var p artifactVersionPayload
			if decodePayload(ev, &p) == nil && docs[p.ArtifactID] {
				written[p.ArtifactID] = true
			}
		}
	}
	var perDoc []int
	for id := range written {
		perDoc = append(perDoc, openRoots[id])
		c.WrittenDocsOpenRootsSum += openRoots[id]
	}
	c.WrittenDocs = len(perDoc)
	if len(perDoc) > 0 {
		sort.Ints(perDoc)
		mid := len(perDoc) / 2
		if len(perDoc)%2 == 1 {
			c.WrittenDocsOpenRootsMedian = float64(perDoc[mid])
		} else {
			c.WrittenDocsOpenRootsMedian = float64(perDoc[mid-1]+perDoc[mid]) / 2
		}
	}
	return c
}

func versionSizes(versions []servedVersion, final int) []int {
	out := make([]int, final)
	for i := range out {
		out[i] = -1
	}
	for _, v := range versions {
		if v.Number >= 1 && v.Number <= final && v.Size != nil {
			out[v.Number-1] = *v.Size
		}
	}
	return out
}

func versionSizesMissing(docs []*replayArtifact) int {
	n := 0
	for _, a := range docs {
		for _, s := range a.VersionSizes {
			if s < 0 {
				n++
			}
		}
	}
	return n
}

func setBlockVersions(st *replayState, byID map[string]servedArtifact) {
	for i := range st.Issues {
		is := &st.Issues[i]
		final := map[string]int{}
		for _, a := range is.Artifacts {
			final[a.ID] = a.Version
		}
		for j := range is.Asks {
			a := &is.Asks[j]
			doc := a.blockDocument()
			if a.BlockID == nil || doc == nil {
				continue
			}
			first := func(at time.Time) int {
				best := 0
				for _, v := range byID[*doc].Versions {
					if !v.CreatedAt.Before(at) && v.Number <= final[*doc] && (best == 0 || v.Number < best) {
						best = v.Number
					}
				}
				return best
			}
			if a.Answer != nil && a.State != "open" {
				a.AnswerVersion = first(a.Answer.At)
			}
			if a.State == "resolved" && a.Resolution != nil {
				a.ResolveVersion = first(a.Resolution.At)
			}
		}
	}
}

func dropResolvedOutsideText(st *replayState, texts map[string]string) {
	for i := range st.Issues {
		is := &st.Issues[i]
		is.Asks = slices.DeleteFunc(is.Asks, func(a replayAsk) bool {
			if a.State != "resolved" {
				return false
			}
			doc := a.blockDocument()
			return doc == nil || !slices.Contains(askBlockIDs(texts[*doc]), *a.BlockID)
		})
	}
}

func askBlockIDs(markdown string) []string {
	blocks := pmdoc.QuestionBlocks(markdown)
	ids := make([]string, len(blocks))
	for i, block := range blocks {
		ids[i] = block.ID
	}
	return ids
}

func windowAnchor(ev replayEvent) (string, *servedAnchor) {
	switch ev.Type {
	case evCommentCreated:
		var c servedCommentEventPayload
		if decodePayload(ev, &c) == nil {
			return c.ID, c.Anchor
		}
	case evAskOpened:
		var a servedAskEventPayload
		if decodePayload(ev, &a) == nil {
			return a.ID, a.Anchor
		}
	}
	return "", nil
}

func anchoredDocs(st *replayState, window []replayEvent) []string {
	set := map[string]bool{}
	for _, is := range st.Issues {
		for _, c := range is.Comments {
			if c.Anchor != nil {
				set[c.Anchor.ArtifactID] = true
			}
		}
		for _, a := range is.Asks {
			if a.Anchor != nil {
				set[a.Anchor.ArtifactID] = true
			}
		}
	}
	for _, ev := range window {
		if _, a := windowAnchor(ev); a != nil && a.ArtifactID != "" {
			set[a.ArtifactID] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func buildBlockMap(version int, markdown string, served []servedArtifactBlock) (*replayBlockMap, int) {
	bm := &replayBlockMap{Version: version, Blocks: []replayBlock{}}
	bad := 0
	for _, s := range served {
		if s.From < 0 || s.To < s.From || s.To > len(markdown) {
			bad++
			continue
		}
		b := replayBlock{ID: s.ID, Type: s.Type, Text: markdown[s.From:s.To]}
		if s.Table != nil {
			for _, r := range s.Table.Rows {
				b.Inner = append(b.Inner, replayInnerBlock{ID: r.ID})
				for _, c := range r.Cells {
					b.Inner = append(b.Inner, replayInnerBlock(c))
				}
			}
		}
		bm.Blocks = append(bm.Blocks, b)
	}
	return bm, bad
}

func (f *replayFetcher) cachedOrUnavailable(ctx context.Context, rel, route, path string) ([]byte, bool, error) {
	bad := filepath.Join(f.raw, rel+".unavailable")
	if _, err := os.Stat(bad); err == nil {
		return nil, false, nil
	}
	body, err := f.cached(ctx, rel, route, path)
	var se *httpStatusError
	if errors.As(err, &se) && se.status != http.StatusUnauthorized && se.status != http.StatusForbidden {
		return nil, false, writeFileAtomic(bad, []byte(strconv.Itoa(se.status)+"\n"))
	}
	return body, err == nil, err
}

func (f *replayFetcher) fetchBlockMaps(ctx context.Context, st *replayState, window []replayEvent, byID map[string]servedArtifact, texts map[string]string) (int, error) {
	stateDocs := map[string]*replayArtifact{}
	for i := range st.Issues {
		for j := range st.Issues[i].Artifacts {
			a := &st.Issues[i].Artifacts[j]
			stateDocs[a.ID] = a
		}
	}
	ids := anchoredDocs(st, window)
	st.BlockMaps = map[string]*replayBlockMap{}
	var mu sync.Mutex
	var unavailable, outOfRange atomic.Int64
	refused := func(err error) error {
		if err == nil {
			unavailable.Add(1)
		}
		return err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(f.conc)
	for _, id := range ids {
		g.Go(func() error {
			body, ok, err := f.cachedOrUnavailable(gctx, filepath.Join("blocks", id+".json"), "/api/v1/artifacts/{id}/blocks",
				"/api/v1/artifacts/"+url.PathEscape(id)+"/blocks")
			if err != nil || !ok {
				return refused(err)
			}
			la, listed := byID[id]
			if !listed {
				meta, ok, err := f.cachedOrUnavailable(gctx, filepath.Join("artifact", id+".json"), "/api/v1/artifacts/{id}",
					"/api/v1/artifacts/"+url.PathEscape(id))
				if err != nil || !ok {
					return refused(err)
				}
				if err := json.Unmarshal(meta, &la); err != nil {
					return fmt.Errorf("artifact %s: %w", id, err)
				}
			}
			cur := 0
			for _, v := range la.Versions {
				cur = max(cur, v.Number)
			}
			var markdown string
			if a := stateDocs[id]; a != nil && a.TextPath != "" && cur == a.Version && a.TextVersion == a.Version {
				markdown = texts[id]
			} else {
				b, ok, err := f.docText(gctx, id, cur)
				if err != nil || !ok {
					return refused(err)
				}
				markdown = string(b)
			}
			var served []servedArtifactBlock
			if err := json.Unmarshal(body, &served); err != nil {
				return fmt.Errorf("artifact %s blocks: %w", id, err)
			}
			bm, bad := buildBlockMap(cur, markdown, served)
			outOfRange.Add(int64(bad))
			mu.Lock()
			st.BlockMaps[id] = bm
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return 0, err
	}
	if n := outOfRange.Load(); n > 0 {
		f.lg.Printf("block maps: %d blocks with a range outside their markdown left out", n)
	}
	return int(unavailable.Load()), nil
}

func countAnchorRules(st replayState, window []replayEvent, texts map[string]string) map[string]int {
	counts := map[string]int{}
	add := func(id string, a *servedAnchor) {
		text, ok := texts[a.ArtifactID]
		if !ok {
			counts["no_text"]++
			return
		}
		blockID := ""
		if a.BlockID != nil {
			blockID = *a.BlockID
		}
		counts[chooseAnchor(text, st.BlockMaps[a.ArtifactID], blockID, a.Quote, a.Orphaned, false, 1, a.ArtifactID, id).Branch]++
	}
	for _, is := range st.Issues {
		for _, c := range is.Comments {
			if c.Anchor != nil {
				add(c.ID, c.Anchor)
			}
		}
		for _, a := range is.Asks {
			if a.Anchor != nil {
				add(a.ID, a.Anchor)
			}
		}
	}
	for _, ev := range window {
		if ev.Type != evCommentCreated {
			continue
		}
		if id, a := windowAnchor(ev); a != nil {
			add(id, a)
		}
	}
	return counts
}
