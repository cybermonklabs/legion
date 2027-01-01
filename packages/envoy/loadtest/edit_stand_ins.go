package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	editNearTexts    = 0.05
	editStep         = 0.6180339887498949
	editNoStandIn    = "production's edited documents name no later version of such a document"
	editGroupSpec    = 0
	editGroupIssue   = 1
	editGroupProject = 2
)

type editCandidate struct {
	id      string
	owner   string
	spec    bool
	project bool
	recent  bool
	texts   int64
}

type editPlace struct{ id, owner, pick string }

type editStandIn struct {
	editCandidate
	versions float64
	places   []editPlace
}

func (s *editStandIn) group() int {
	switch {
	case s.spec:
		return editGroupSpec
	case s.project:
		return editGroupProject
	}
	return editGroupIssue
}

func (s *editStandIn) source(hole string) string {
	if hole == "key" {
		return s.owner
	}
	return s.id
}

func (s *editStandIn) replicaFrom(replica int) int {
	for s.places[replica%len(s.places)].id == "" {
		replica++
	}
	return replica % len(s.places)
}

type editCell struct {
	spec  bool
	class int
}

func (c editCell) String() string {
	kind := "documents other than specs"
	if c.spec {
		kind = "specs"
	}
	return fmt.Sprintf("%s with %s texts", kind, editClasses[c.class].name)
}

func chooseStandIns(units []editUnit, held []editCandidate, editable func(editCandidate) (bool, error)) ([]*editStandIn, map[editCell]float64, error) {
	type candidate struct {
		*editStandIn
		checked, out bool
	}
	cells := map[editCell][]*candidate{}
	for _, c := range held {
		cell := editCell{c.spec, editClassOf(c.texts)}
		cells[cell] = append(cells[cell], &candidate{editStandIn: &editStandIn{editCandidate: c}})
	}
	nearest := func(u editUnit, among []*candidate) *candidate {
		near := func(c *candidate) int64 { return max(c.texts-u.texts, u.texts-c.texts) }
		limit := int64(math.MaxInt64)
		for _, c := range among {
			if !c.out {
				limit = min(limit, near(c))
			}
		}
		limit = max(limit, int64(editNearTexts*float64(u.texts)))
		var best *candidate
		for _, c := range among {
			if c.out || near(c) > limit {
				continue
			}
			if best == nil || cmp.Or(-compareBool(c.project == u.project, best.project == u.project), cmp.Compare(c.versions, best.versions),
				-compareBool(c.recent, best.recent), cmp.Compare(near(c), near(best))) < 0 {
				best = c
			}
		}
		return best
	}
	units = slices.Clone(units)
	slices.SortStableFunc(units, func(a, b editUnit) int {
		return cmp.Or(cmp.Compare(b.texts, a.texts), cmp.Compare(b.versions, a.versions))
	})
	missing := map[editCell]float64{}
	var chosen []*editStandIn
	for _, u := range units {
		cell := editCell{u.spec, editClassOf(u.texts)}
		best := nearest(u, cells[cell])
		for best != nil && !best.checked {
			ok, err := editable(best.editCandidate)
			if err != nil {
				return nil, nil, err
			}
			if best.checked, best.out = true, !ok; !ok {
				best = nearest(u, cells[cell])
			}
		}
		if best == nil {
			missing[cell] += u.versions
			continue
		}
		if best.versions == 0 {
			chosen = append(chosen, best.editStandIn)
		}
		best.versions += u.versions
	}
	slices.SortStableFunc(chosen, func(a, b *editStandIn) int { return cmp.Or(cmp.Compare(a.texts, b.texts), strings.Compare(a.id, b.id)) })
	return chosen, missing, nil
}

type editSequence struct {
	standIns []*editStandIn
	sums     []float64
	at       float64
}

func newEditSequence(standIns []*editStandIn) *editSequence {
	q := &editSequence{standIns: standIns}
	sum := 0.0
	for _, s := range standIns {
		sum += s.versions
		q.sums = append(q.sums, sum)
	}
	return q
}

func (q *editSequence) next() *editStandIn {
	q.at = math.Mod(q.at+editStep, 1)
	x := q.at * q.sums[len(q.sums)-1]
	i, _ := slices.BinarySearchFunc(q.sums, x, func(sum, x float64) int {
		if sum <= x {
			return -1
		}
		return 1
	})
	return q.standIns[min(i, len(q.standIns)-1)]
}

type editOrder struct {
	groups []*editSequence
	shares []float64
	owed   []float64
}

func newEditOrder(groups []*editSequence, shares []float64) *editOrder {
	return &editOrder{groups: groups, shares: shares, owed: make([]float64, len(groups))}
}

func (o *editOrder) next() *editStandIn {
	pick := 0
	for g := range o.shares {
		o.owed[g] += 1 / float64(len(o.shares))
		if o.owed[g] > o.owed[pick] {
			pick = g
		}
	}
	o.owed[pick]--
	return o.groups[pick].next()
}

func (d *mixDrawer) standIn(pool *mixTargetPool) *editStandIn {
	if !d.pinArrival || !d.pinReady || d.pinPool != pool {
		d.pinStandIn = pool.order.next()
	}
	return d.pinStandIn
}

type mixEditPlan struct {
	input    *editDocumentsInput
	standIns []*editStandIn
	planned  editReadsByKind
}

func (plan *mixEditPlan) moves() [][]string {
	cells := map[editCell][]string{}
	var order []editCell
	for _, s := range plan.standIns {
		cell := editCell{s.spec, editClassOf(s.texts)}
		if cells[cell] == nil {
			order = append(order, cell)
		}
		for _, place := range s.places {
			if place.id != "" {
				cells[cell] = append(cells[cell], place.id)
			}
		}
	}
	out := make([][]string, 0, len(order))
	for _, cell := range order {
		out = append(out, cells[cell])
	}
	return out
}

func (s *mixSetup) acceptedPerSecond(mount string) float64 {
	var sum float64
	for _, e := range s.entries {
		if e.Method+" "+e.Route == mount && !e.oneProject {
			sum += e.total * (1 - refusedShare(e.source))
		}
	}
	return sum
}

func (s *mixSetup) acceptedPerHour(mount string) float64 {
	var sum float64
	for _, e := range s.entries {
		if e.Method+" "+e.Route == mount && !e.oneProject && !e.toppedUp {
			sum += s.perSecond(e.perDay, e.perHour) * time.Hour.Seconds() * (1 - refusedShare(e.source))
		}
	}
	return sum
}

func (kinds mixKindDraw) sentShare(name string) float64 {
	var of, total int64
	for _, kind := range kinds {
		if kind.notSent != "" {
			continue
		}
		total += kind.day
		if kind.name == name {
			of += kind.day
		}
	}
	return float64(of) / float64(max(total, 1))
}

func loadMixEditPlan(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	in := s.opt.editDocuments
	edits := s.acceptedPerSecond(mixDocumentEditRoute)
	if in == nil || edits == 0 {
		return nil
	}
	held, err := readEditCandidates(ctx, conn, p, s)
	if err != nil {
		return fmt.Errorf("the documents that the load may edit: %w", err)
	}
	form, err := versions.ReadForm(ctx, conn)
	if err != nil {
		return err
	}
	units := in.File.later()
	chosen, missing, err := chooseStandIns(units, held, func(c editCandidate) (bool, error) {
		vs, err := readEditVersions(ctx, conn, form, c.id, mixNewestVersions)
		if err != nil {
			return false, fmt.Errorf("the versions of %s: %w", c.id, err)
		}
		return changes(vs), nil
	})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return missingStandIns(units, missing)
	}
	if err := readEditPlaces(ctx, conn, p, s, chosen); err != nil {
		return fmt.Errorf("the replicas of the documents to edit: %w", err)
	}
	plan := &mixEditPlan{input: in, standIns: chosen}
	if err := plan.schedule(p, s, edits); err != nil {
		return err
	}
	p.edits = plan
	return nil
}

func changes(newestFirst []mixEditVersion) bool {
	for _, older := range newestFirst {
		if older.text != newestFirst[0].text {
			return planEditWalk([]mixEditVersion{newestFirst[0], older}) != nil
		}
	}
	return false
}

func missingStandIns(units []editUnit, missing map[editCell]float64) error {
	var total [2]float64
	for _, u := range units {
		total[kindIndex(u.spec)] += u.versions
	}
	var lacks []string
	for _, spec := range []bool{true, false} {
		for class := range editClasses {
			cell := editCell{spec, class}
			if n := missing[cell]; n > 0 {
				lacks = append(lacks, fmt.Sprintf("%s (%.1f%% of production's later versions of such documents)", cell, 100*n/total[kindIndex(spec)]))
			}
		}
	}
	return fmt.Errorf("-%s: the copy holds no document that the load can edit of these classes: %s", editDocumentsFlag, strings.Join(lacks, "; "))
}

func readEditCandidates(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) ([]editCandidate, error) {
	twin := ""
	if s.copy.Multiple > 1 {
		twin = ` and exists (select 1 from public.artifacts twin where twin.id = md5(a.id::text || ':1')::uuid)`
	}
	_, from, to := s.uploadWindow()
	var standing *time.Time
	if recovery := s.copy.Clone.RecoveryPoint; !recovery.IsZero() {
		at := recovery.Add(time.Duration(s.copy.TimeShiftSeconds * float64(time.Second)))
		standing = &at
	}
	rows, err := conn.Query(ctx, `with editable as materialized (
			select a.id, coalesce(a.issue_key, a.project_key) as owner, a.is_primary as spec, a.issue_key is null as project, `+mixLaterVersions(" and "+mixWithin("v.created_at", from, to))+` as recent
			from public.artifacts a where `+mixEditable("")+` and `+mixUnmarkedArtifactName+` and a.id::text <> all($1::text[])`+twin+`)
		select d.id::text, d.owner, d.spec, d.project, d.recent, s.texts from editable d
		cross join lateral (select count(*) as texts from (`+editScopeTexts+`) q where q.created_at < coalesce($2::timestamptz, 'infinity')) s
		order by md5(d.id::text)`, p.closes.ids(), standing)
	if err != nil {
		return nil, err
	}
	var out []editCandidate
	var c editCandidate
	_, err = pgx.ForEachRow(rows, []any{&c.id, &c.owner, &c.spec, &c.project, &c.recent, &c.texts}, func() error {
		out = append(out, c)
		return nil
	})
	return out, err
}

func readEditPlaces(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup, chosen []*editStandIn) error {
	multiple := max(1, s.copy.Multiple)
	type at struct{ standIn, replica int }
	of := map[string]at{}
	ids := make([]string, 0, len(chosen)*multiple)
	for i, stand := range chosen {
		stand.places = make([]editPlace, multiple)
		for k := range multiple {
			id := copyReplicaID(stand.id, k)
			of[id] = at{i, k}
			ids = append(ids, id)
		}
	}
	rows, err := conn.Query(ctx, `with named as materialized (select a.id, count(*) over (partition by a.issue_key, a.project_key, a.name) > 1 as shared from public.artifacts a)
		select a.id::text, coalesce(a.issue_key, a.project_key), a.id::text || ' ' || case when named.shared then a.slug else a.name end
		from public.artifacts a join named on named.id = a.id
		where a.id = any($1::text[]::uuid[]) and a.id::text <> all($2::text[]) and `+mixEditable(""), ids, p.closes.ids())
	if err != nil {
		return err
	}
	var place editPlace
	if _, err := pgx.ForEachRow(rows, []any{&place.id, &place.owner, &place.pick}, func() error {
		held := of[place.id]
		chosen[held.standIn].places[held.replica] = place
		return nil
	}); err != nil {
		return err
	}
	for _, stand := range chosen {
		if !slices.ContainsFunc(stand.places, func(place editPlace) bool { return place.id != "" }) {
			return fmt.Errorf("no replica of document %s can be edited", stand.id)
		}
	}
	return nil
}

func (plan *mixEditPlan) schedule(p *mixPools, s *mixSetup, edits float64) error {
	groups := make([]*editSequence, editGroupProject+1)
	members := make([][]*editStandIn, len(groups))
	wanted := make([]float64, len(groups))
	for _, stand := range plan.standIns {
		members[stand.group()] = append(members[stand.group()], stand)
		wanted[stand.group()] += stand.versions
	}
	for g := range groups {
		groups[g] = newEditSequence(members[g])
	}
	uploads := make([]float64, len(groups))
	for g, mount := range map[int]string{editGroupIssue: mixIssueUploadRoute, editGroupProject: mixProjectUploadRoute} {
		kinds := p.weights.of(mount)
		for _, kind := range kinds {
			if kind.name != mixKindNewVersion || kind.write == nil {
				continue
			}
			kind.notSent, kind.pool = editNoStandIn, nil
			if len(members[g]) > 0 {
				kind.notSent, kind.pool = "", editTargets(members[g], kind.spec.hole)
				kind.pool.order = newEditOrder([]*editSequence{newEditSequence(members[g])}, []float64{1})
			}
		}
		uploads[g] = s.acceptedPerSecond(mount) * kinds.sentShare(mixKindNewVersion)
	}
	production := plan.input.File.reads().Later
	shares := editShares(wanted, uploads, edits, production.specShare())
	pool := editTargets(plan.standIns, mixTargetSpecs[mixDocumentEditRoute].hole)
	pool.order = newEditOrder(groups, shares)
	p.targets[mixDocumentEditRoute] = pool
	hourly := time.Hour.Seconds() / s.opt.multiple()
	var planned [2][]editWeight
	for _, stand := range plan.standIns {
		g := stand.group()
		kind := kindIndex(stand.spec)
		planned[kind] = append(planned[kind], editWeight{versions: hourly * (edits*shares[g] + uploads[g]) * stand.versions / wanted[g], texts: stand.texts})
	}
	plan.planned = readsByKind(planned, editReadsOf(planned[0]).Versions)
	return errors.Join(offMean("specs", plan.planned.Specs, production.Specs), offMean("all edited documents", plan.planned.All, production.All))
}

func (r editReadsByKind) specShare() float64 {
	if r.All.Versions == 0 {
		return 0
	}
	return 1 - r.Others.Versions/r.All.Versions
}

func editShares(wanted, uploads []float64, edits, specs float64) []float64 {
	var later float64 = edits
	for _, n := range uploads {
		later += n
	}
	shares := make([]float64, len(wanted))
	shares[editGroupSpec] = min(1, later*specs/edits)
	others := wanted[editGroupIssue] + wanted[editGroupProject]
	var left float64
	for _, g := range []int{editGroupIssue, editGroupProject} {
		if others > 0 {
			shares[g] = max(0, later*(1-specs)*wanted[g]/others-uploads[g])
		}
		left += shares[g]
	}
	for _, g := range []int{editGroupIssue, editGroupProject} {
		if left > 0 {
			shares[g] *= (1 - shares[editGroupSpec]) / left
		}
	}
	return shares
}

func offMean(of string, planned, production editReads) error {
	off := editMeanOff(planned, production)
	if math.Abs(off) <= editMeanLimit {
		return nil
	}
	return fmt.Errorf("-%s: the load would make the server read %.1f texts after a new version of %s, %+.0f%% from production's %.1f; the limit is %.0f%%",
		editDocumentsFlag, planned.MeanTexts, of, 100*off, production.MeanTexts, 100*editMeanLimit)
}

func editMeanOff(of, production editReads) float64 {
	if production.Versions == 0 || of.MeanTexts == production.MeanTexts {
		return 0
	}
	return of.MeanTexts/production.MeanTexts - 1
}

func editTargets(standIns []*editStandIn, hole string) *mixTargetPool {
	pool := newMixTargetPool(true, func(context.Context, *pgx.Conn) ([]mixTarget, error) { return nil, nil })
	for _, stand := range standIns {
		for k, place := range stand.places {
			if place.id == "" {
				continue
			}
			t := mixTarget{id: place.id, source: stand.source(hole), replica: k}
			if hole == "key" {
				t.id = place.owner
			}
			pool.hold(t)
		}
	}
	return pool
}
