package main

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"mime"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	mixKindFile        = "file"
	mixKindNewDocument = "new document"
	mixKindNewVersion  = "new version of a document"
	mixKindMarkdown    = "text of a document of the nearest size"
	mixMarkdownType    = "text/markdown"
	mixWordsType       = "text/plain; charset=utf-8"
	mixBytesType       = "application/octet-stream"
)

var mixTextTypes = map[string]bool{
	"application/json": true, "application/x-ndjson": true, "application/xml": true, "application/yaml": true, "application/x-yaml": true,
	"application/toml": true, "application/x-sh": true, "application/javascript": true, "application/sql": true, "image/svg+xml": true,
}

func mixTextType(declared string) bool {
	typ, _, err := mime.ParseMediaType(declared)
	return err == nil && (strings.HasPrefix(typ, "text/") || mixTextTypes[typ])
}

func (s *mixSetup) fileUpload(r *rand.Rand, in mixBodyIn) mixUpload {
	up := mixUpload{Name: in.marker + ".bin", Type: mixBytesType}
	if in.session != "" {
		up.Actor = sessionActor(in.session)
	}
	if sizes := s.pools.uploadSizes; len(sizes) > 0 {
		i := r.IntN(len(sizes))
		up.Size = sizes[i]
		if i < len(s.pools.uploadWords) && s.pools.uploadWords[i] {
			up.Name, up.Type, up.Words = in.marker+".txt", mixWordsType, true
		}
	}
	return up
}

func (l *mixWeighedLoad) uploads(ctx context.Context, project bool) (mixKindDraw, error) {
	var newDocuments, newFiles, documentVersions, fileVersions int64
	if err := l.conn.QueryRow(ctx, `select count(*) filter (where a.kind = 'doc' and not a.is_primary), count(*) filter (where a.kind <> 'doc')
		from public.artifacts a where a.session_id is null and (a.issue_key is null) = $1 and `+l.day("a.created_at"), project).Scan(&newDocuments, &newFiles); err != nil {
		return nil, fmt.Errorf("the day's new documents and files: %w", err)
	}
	if err := l.conn.QueryRow(ctx, `select count(*) filter (where a.kind = 'doc'), count(*) filter (where a.kind <> 'doc')
		from public.events e join public.artifacts a on a.id = (e.payload->>'artifact_id')::uuid
		where e.type = '`+evArtifactVersion+`' and `+l.day("e.created_at")+` and (e.payload->'version'->>'number')::bigint > 1
			and a.session_id is null and (a.issue_key is null) = $1`, project).Scan(&documentVersions, &fileVersions); err != nil {
		return nil, fmt.Errorf("the day's new versions: %w", err)
	}
	files := newFiles + fileVersions
	kinds := mixKindDraw{
		{name: mixKindFile, day: files, write: func(d *mixDrawer, r *rand.Rand, in mixBodyIn, _ mixTarget) any { return d.s.fileUpload(r, in) }},
		{name: mixKindNewDocument, day: newDocuments},
		{name: mixKindNewVersion, day: mixUploadedVersions(documentVersions, files+newDocuments, l.setup.editsPerUpload())},
	}
	if len(l.pools.uploadSizes) == 0 {
		kinds[0].notSent = "the copy holds no file version of that day"
	}
	if err := l.newDocuments(ctx, kinds[1], project); err != nil {
		return nil, err
	}
	return kinds, l.newVersions(ctx, kinds[2], project)
}

func mixUploadedVersions(versions, others int64, editsPerUpload float64) int64 {
	return int64(math.Round(max(0, (float64(versions)-editsPerUpload*float64(others))/(1+editsPerUpload))))
}

func (s *mixSetup) editsPerUpload() float64 {
	var edits, uploads float64
	for _, route := range s.doc.Routes {
		var total float64
		for _, n := range route.Statuses {
			total += n
		}
		if total <= 0 {
			continue
		}
		accepted := route.RequestsPerDay * route.Statuses["2xx"] / total
		switch mount := route.Method + " " + route.Route; {
		case mount == mixDocumentEditRoute:
			edits += accepted
		case mixUploads[mount]:
			uploads += accepted
		}
	}
	if uploads <= 0 {
		return 0
	}
	return edits / uploads
}

func (l *mixWeighedLoad) newDocuments(ctx context.Context, kind *mixWeighedKind, project bool) error {
	if kind.day == 0 {
		return nil
	}
	form, err := versionForm(ctx, l.conn)
	if err != nil {
		return err
	}
	texts, err := l.texts(ctx, form, `where a.kind = 'doc' and not a.is_primary and a.session_id is null and (a.issue_key is null) = `+fmt.Sprint(project)+`
		and `+l.day("a.created_at"), `and v.number = 1`, mixNewDocumentLimit, mixNewDocumentBytes)
	if err != nil {
		return fmt.Errorf("the day's new documents: %w", err)
	}
	texts = slices.DeleteFunc(texts, func(text string) bool { return !mixStandsAlone(text) })
	if len(texts) == 0 {
		kind.notSent = mixNoDayText
	}
	kind.write = func(d *mixDrawer, r *rand.Rand, in mixBodyIn, _ mixTarget) any {
		up := mixUpload{Name: in.marker + ".md", Type: mixMarkdownType, Text: texts[r.IntN(len(texts))]}
		up.Size = len(up.Text)
		if in.session != "" {
			up.Actor = sessionActor(in.session)
		}
		return up
	}
	return nil
}

func (l *mixWeighedLoad) texts(ctx context.Context, form versions.Form, documents, version string, limit, most int) ([]string, error) {
	rows, err := l.conn.Query(ctx, `select coalesce(v.text, '') from (select a.id from public.artifacts a `+documents+` order by md5(a.id::text) limit $1) d
		cross join lateral (select `+form.TextOf("v")+` as text from public.artifact_versions v
			where v.artifact_id = d.id and `+form.IsDocument("v")+` `+version+` order by v.number desc limit 1) v
		order by md5(d.id::text)`, limit)
	if err != nil {
		return nil, err
	}
	var texts []string
	var text string
	held := 0
	_, err = pgx.ForEachRow(rows, []any{&text}, func() error {
		if text != "" && len(text) <= mixMarkdownMax && held+len(text) <= most {
			texts, held = append(texts, text), held+len(text)
		}
		return nil
	})
	return texts, err
}

func mixStandsAlone(text string) bool {
	if _, err := docs.SeedRendering(text); err != nil {
		return false
	}
	tree, err := pmdoc.ParseRendering(text)
	if err != nil {
		return false
	}
	for _, pointer := range pmdoc.BlockPointers(tree) {
		if !strings.HasPrefix(pointer.Ref, "#") {
			return false
		}
	}
	if err := pmdoc.CheckIssueTies(tree, nil, func() (string, error) { return "-", nil }); err != nil {
		return false
	}
	alone := true
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			if _, readings := pmdoc.TypedContent(node); len(readings) > 0 {
				alone = false
			}
		}
		return alone
	})
	return alone
}

func (l *mixWeighedLoad) newVersions(ctx context.Context, kind *mixWeighedKind, project bool) error {
	if kind.day == 0 {
		return nil
	}
	const pick = `a.id::text || ' ' || case when exists (select 1 from public.artifacts o where o.id <> a.id and o.name = a.name
			and o.issue_key is not distinct from a.issue_key and o.project_key is not distinct from a.project_key) then a.slug else a.name end`
	owner, owned := `a.issue_key`, mixOpenIssueDocument
	if project {
		owner, owned = `a.project_key`, `a.issue_key is null`
	}
	if err := l.targets(ctx, kind, mixTargetSpec{hole: "key", project: project, decode: decodePicks,
		held: `select q.key, '', '', ` + mixPicksOf + ` from (
			select distinct ` + owner + ` as key, ` + pick + ` as pick, a.created_at as at
			from public.events e join public.artifacts a on a.id = (e.payload->>'artifact_id')::uuid
			where e.type = '` + evArtifactVersion + `' and ` + l.day("e.created_at") + ` and (e.payload->'version'->>'number')::bigint > 1
				and not a.is_primary and ` + mixUnmarkedArtifactName + ` and ` + owned + ` and ` + mixLiveDocument + `) q group by q.key`}); err != nil {
		return err
	}
	kind.write = func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
		if d.s.edits == nil {
			return nil
		}
		id, name, _ := strings.Cut(t.picked(r), " ")
		v := &mixNewVersion{walks: d.s.edits, id: id, upload: mixUpload{Name: name, Type: mixMarkdownType, Summary: in.marker}, unsent: func() { kind.unsent.Add(1) }}
		if in.session != "" {
			v.upload.Actor = sessionActor(in.session)
		}
		return v
	}
	return nil
}

type mixNewVersion struct {
	walks  *mixEditWalks
	id     string
	upload mixUpload
	unsent func()
}

func (v *mixNewVersion) eventType() string { return evArtifactVersion }

func (v *mixNewVersion) write(ctx context.Context, call func(body any) callResult) (callResult, bool) {
	slot := v.walks.hold(ctx, v.id)
	defer slot.mu.Unlock()
	defer v.walks.keep(slot)
	if !slot.read || slot.adrift || slot.walk == nil {
		v.unsent()
		return callResult{}, false
	}
	text, down, err := v.walks.nextText(ctx, v.id, slot.walk)
	if err != nil || text == "" {
		v.unsent()
		return callResult{err: err}, false
	}
	v.upload.Text, v.upload.Size, v.upload.Deletes = text, len(text), slot.deletes
	slot.token = ""
	res := call(v.upload)
	switch {
	case res.mayHaveLanded():
		slot.adrift = true
	case res.ok():
		slot.walk.answered(down, true)
	}
	v.upload.Text = ""
	return res, true
}

func uploadedSize(body any) (int, bool) {
	switch body := body.(type) {
	case mixUpload:
		return body.Size, true
	case *mixNewVersion:
		return body.upload.Size, true
	}
	return 0, false
}

func (ws *mixEditWalks) keep(slot *mixEditSlot) {
	if slot.walk == nil || slot.kept {
		return
	}
	var held int64
	for _, text := range slot.walk.texts {
		held += int64(len(text))
	}
	if ws.keptBytes.Add(held) <= mixUploadWalkBytes {
		slot.kept = true
		return
	}
	ws.keptBytes.Add(-held)
	slot.read, slot.walk = false, nil
}

func (ws *mixEditWalks) nextText(ctx context.Context, id string, walk *mixEditWalk) (text string, down bool, err error) {
	rows, err := ws.pool.Query(ctx, `select block_id from public.asks
		where block_artifact_id = $1::uuid and state in ('open', 'answered') and block_id is not null`, id)
	if err != nil {
		return "", false, err
	}
	asked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", false, err
	}
	body, down := walk.next()
	keeps, err := keepsAsks(asked, body)
	if err != nil {
		return "", false, err
	}
	if !keeps {
		switch {
		case down && walk.depth > 0:
			body = walk.steps[walk.depth-1].redo
		case !down && walk.depth < len(walk.steps):
			body = walk.steps[walk.depth].undo
		default:
			return "", false, nil
		}
		down = !down
		if keeps, err = keepsAsks(asked, body); err != nil || !keeps {
			return "", false, err
		}
	}
	walk.back = down
	return body.target, down, nil
}

func keepsAsks(asked []string, body mixEditBody) (bool, error) {
	if len(asked) == 0 {
		return true, nil
	}
	held := func(text string) (map[string]bool, error) {
		tree, err := pmdoc.ParseRendering(text)
		if err != nil {
			return nil, err
		}
		ids := map[string]bool{}
		pmdoc.WalkAskBlocks(tree, func(id string) { ids[id] = true })
		return ids, nil
	}
	before, err := held(body.source)
	if err != nil {
		return false, err
	}
	after, err := held(body.target)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(asked, func(id string) bool { return before[id] && !after[id] }), nil
}

func (l *mixWeighedLoad) conversions(ctx context.Context, file bool) (mixKindDraw, error) {
	w := l.weights
	if w.converted == nil {
		form, err := versionForm(ctx, l.conn)
		if err != nil {
			return nil, err
		}
		if w.converted, err = l.texts(ctx, form, `where `+mixLiveDocument, ``, mixConvertedLimit, mixConvertedBytes); err != nil {
			return nil, fmt.Errorf("the documents to convert: %w", err)
		}
		slices.SortStableFunc(w.converted, func(a, b string) int { return cmp.Compare(len(a), len(b)) })
	}
	kind := &mixWeighedKind{name: mixKindMarkdown, day: int64(len(w.converted)), write: func(_ *mixDrawer, r *rand.Rand, in mixBodyIn, _ mixTarget) any {
		text := in.marker + "\n\n" + nearestText(w.converted, answerSize(l.entry, r))
		if file {
			return map[string]any{"file": []byte(text)}
		}
		return map[string]any{"markdown": text}
	}}
	if len(w.converted) == 0 {
		return nil, nil
	}
	return mixKindDraw{kind}, nil
}

func nearestText(byLength []string, size int) string {
	at, _ := slices.BinarySearchFunc(byLength, size, func(text string, size int) int { return cmp.Compare(len(text), size) })
	if at == len(byLength) || (at > 0 && size-len(byLength[at-1]) < len(byLength[at])-size) {
		at--
	}
	return byLength[at]
}
