package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	editNear          = 0.05
	editReach         = 0.15
	editSmallSize     = 0.4
	editHourlyFloor   = 12.0
	editHourlySlack   = 0.01
	editWorstKept     = 10
	editChooseTimeout = 10 * time.Minute
	editStep          = 0.6180339887498949
	editNoStandIn     = "production's edited documents name no later version of such a document"
	editGroupSpec     = 0
	editGroupIssue    = 1
	editGroupProject  = 2
)

type editCandidate struct {
	id      string
	owner   string
	spec    bool
	project bool
	recent  bool
	texts   int64
	length  int64
	rank    int
	crowd   int
}

type editPlace struct{ id, owner, pick string }

type editStandIn struct {
	editCandidate
	versions float64
	hourly   float64
	bound    float64
	places   []editPlace
}

func (s *editStandIn) group() int { return editGroupOf(s.spec, s.project) }

func (u editUnit) group() int { return editGroupOf(u.spec, u.project) }

func editGroupOf(spec, project bool) int {
	switch {
	case spec:
		return editGroupSpec
	case project:
		return editGroupProject
	}
	return editGroupIssue
}

func (u editUnit) bound() float64 { return max(u.versions, editHourlyFloor) }

func fullestReplica(held []bool) int {
	if !slices.Contains(held, true) {
		return 0
	}
	draws := make([]int, len(held))
	for at := range held {
		for !held[at%len(held)] {
			at++
		}
		draws[at%len(held)]++
	}
	return slices.Max(draws)
}

func (s *editStandIn) fullestPlace() int {
	held := make([]bool, len(s.places))
	for k, place := range s.places {
		held[k] = place.id != ""
	}
	return fullestReplica(held)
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

type editPair struct {
	unit     editUnit
	standIn  *editStandIn
	versions float64
}

type editChoice struct {
	standIns []*editStandIn
	pairs    []editPair
	missing  map[editCell]float64
}

type editScale struct {
	lengths bool
	means   [2]editReads
}

func editScaleOf(units []editUnit) editScale {
	var weights [2][]editWeight
	for _, u := range units {
		weights[kindIndex(u.spec)] = append(weights[kindIndex(u.spec)], u.editWeight)
	}
	scale := editScale{means: [2]editReads{editReadsOf(weights[0]), editReadsOf(weights[1])}}
	scale.lengths = scale.means[0].MeanLength+scale.means[1].MeanLength > 0
	return scale
}

func (scale editScale) size(spec bool, texts, length int64) (ofTexts, ofLength float64) {
	means := scale.means[kindIndex(spec)]
	ofTexts = math.Abs(float64(texts)) / max(means.MeanTexts, 1)
	if scale.lengths {
		ofLength = math.Abs(float64(length)) / max(means.MeanLength, 1)
	}
	return ofTexts, ofLength
}

func (scale editScale) away(u editUnit, c *editStandIn) float64 {
	ofTexts, ofLength := scale.size(u.spec, c.texts-u.texts, c.length-u.length)
	return ofTexts + ofLength
}

func (scale editScale) first(u editUnit, c *editStandIn) float64 {
	if !u.heavy || !scale.lengths {
		return scale.away(u, c)
	}
	_, ofLength := scale.size(u.spec, 0, c.length-u.length)
	return ofLength
}

func (scale editScale) nearest(u editUnit, among []*editOption, taken []*editOption, hourly, reach float64) *editOption {
	var open, fit []*editOption
	for _, c := range among {
		if c.out || slices.Contains(taken, c) {
			continue
		}
		open = append(open, c)
		if c.hourly+hourly*float64(max(1, c.crowd)) <= max(c.bound, u.bound())*(1+editHourlySlack) {
			fit = append(fit, c)
		}
	}
	if len(fit) > 0 {
		open = fit
	}
	if len(open) == 0 {
		return nil
	}
	least := math.Inf(1)
	for _, c := range open {
		least = min(least, scale.first(u, c.editStandIn))
	}
	ofTexts, ofLength := scale.size(u.spec, u.texts, u.length)
	size := ofTexts + ofLength
	if scale.lengths {
		size = max(size, editSmallSize)
	}
	near, far := max(least, editNear*size), max(least, reach*size)
	asLong := func(c *editOption) bool {
		return !scale.lengths || (c.length > editLongLength) == (u.length > editLongLength)
	}
	textsOff := func(c *editOption) int64 {
		if !u.heavy || !scale.lengths {
			return 0
		}
		return max(c.texts-u.texts, u.texts-c.texts)
	}
	order := func(a, b *editOption) int {
		awayA, awayB := scale.first(u, a.editStandIn), scale.first(u, b.editStandIn)
		return cmp.Or(
			-compareBool(asLong(a), asLong(b)),
			-compareBool(a.project == u.project, b.project == u.project),
			-compareBool(a.rank == u.rank, b.rank == u.rank),
			-compareBool(awayA <= near, awayB <= near),
			cmp.Compare(textsOff(a), textsOff(b)),
			cmp.Compare(a.versions, b.versions),
			-compareBool(a.recent, b.recent),
			cmp.Compare(awayA, awayB))
	}
	open = slices.DeleteFunc(open, func(c *editOption) bool { return scale.first(u, c.editStandIn) > far })
	return slices.MinFunc(open, order)
}

type editOption struct {
	*editStandIn
	checked, out bool
}

func chooseStandIns(units []editUnit, held []editCandidate, paces editGroups, reach float64, editable func(editCandidate) (bool, error)) (editChoice, error) {
	cells := map[editCell][]*editOption{}
	for _, c := range held {
		cell := editCell{c.spec, editClassOf(c.texts)}
		cells[cell] = append(cells[cell], &editOption{editStandIn: &editStandIn{editCandidate: c}})
	}
	scale := editScaleOf(units)
	units = slices.Clone(units)
	slices.SortStableFunc(units, func(a, b editUnit) int {
		return cmp.Or(cmp.Compare(b.versions*float64(b.length), a.versions*float64(a.length)), cmp.Compare(b.texts, a.texts), cmp.Compare(b.versions, a.versions))
	})
	out := editChoice{missing: map[editCell]float64{}}
	for _, u := range units {
		cell := editCell{u.spec, editClassOf(u.texts)}
		hourly := paces[u.group()] * u.versions
		parts := max(1, int(math.Ceil(hourly/u.bound()-editHourlySlack)))
		var taken []*editOption
		for len(taken) < parts {
			c := scale.nearest(u, cells[cell], taken, hourly/float64(parts), reach)
			if c == nil {
				break
			}
			if !c.checked {
				ok, err := editable(c.editCandidate)
				if err != nil {
					return editChoice{}, err
				}
				if c.checked, c.out = true, !ok; !ok {
					continue
				}
			}
			taken = append(taken, c)
		}
		if len(taken) == 0 {
			out.missing[cell] += u.versions
			continue
		}
		share := 1 / float64(len(taken))
		for _, c := range taken {
			if c.versions == 0 {
				out.standIns = append(out.standIns, c.editStandIn)
			}
			c.versions += share * u.versions
			c.hourly += share * hourly * float64(max(1, c.crowd))
			c.bound = max(c.bound, u.bound())
			out.pairs = append(out.pairs, editPair{unit: u, standIn: c.editStandIn, versions: share * u.versions})
		}
	}
	slices.SortStableFunc(out.standIns, func(a, b *editStandIn) int {
		return cmp.Or(cmp.Compare(a.texts, b.texts), strings.Compare(a.id, b.id))
	})
	return out, nil
}

func settleStandIns(units []editUnit, held []editCandidate, paces editGroups, editable func(editCandidate) (bool, error), accept func(editChoice) error) error {
	known := map[string]bool{}
	once := func(c editCandidate) (bool, error) {
		ok, held := known[c.id]
		if held {
			return ok, nil
		}
		ok, err := editable(c)
		known[c.id] = ok
		return ok, err
	}
	reaches := []float64{editNear}
	if editScaleOf(units).lengths {
		reaches = []float64{editReach, editNear}
	}
	var refused error
	for _, reach := range reaches {
		choice, err := chooseStandIns(units, held, paces, reach, once)
		if err != nil {
			return err
		}
		if len(choice.missing) > 0 {
			return missingStandIns(units, choice.missing)
		}
		if refused = accept(choice); refused == nil {
			return nil
		}
	}
	return refused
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
	for g, share := range o.shares {
		o.owed[g] += share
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
	pairs    []editPair
	units    []editUnit
	held     []editHeld
	planned  editReadsByKind
	most     editMostVersions
	multiple float64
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

func (kinds mixKindDraw) shareOnceSent(name string) float64 {
	var of, total int64
	for _, kind := range kinds {
		switch {
		case kind.name == name && kind.write != nil:
			of, total = of+kind.day, total+kind.day
		case kind.notSent == "":
			total += kind.day
		}
	}
	return float64(of) / float64(max(total, 1))
}

type editGroups [editGroupProject + 1]float64

type editRates struct {
	shares []float64
	hourly editGroups
	pace   editGroups
}

func (s *mixSetup) editRates(p *mixPools, edits float64, wanted editGroups) editRates {
	uploads := make([]float64, len(wanted))
	for g, mount := range map[int]string{editGroupIssue: mixIssueUploadRoute, editGroupProject: mixProjectUploadRoute} {
		if wanted[g] > 0 {
			uploads[g] = s.acceptedPerSecond(mount) * p.weights.of(mount).shareOnceSent(mixKindNewVersion)
		}
	}
	out := editRates{shares: editShares(wanted[:], uploads, edits, s.opt.editDocuments.File.reads().Later.specShare())}
	for g, versions := range wanted {
		if versions > 0 {
			perVersion := time.Hour.Seconds() * (edits*out.shares[g] + uploads[g]) / versions
			out.hourly[g] = perVersion / s.opt.multiple()
			out.pace[g] = perVersion * float64(max(1, s.opt.phaseCopies)) / float64(max(1, s.copy.Multiple))
		}
	}
	return out
}

func (s *mixSetup) plansEdits() bool {
	return s.opt.editDocuments != nil && s.acceptedPerSecond(mixDocumentEditRoute) > 0
}

func loadMixEditCandidates(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) ([]editCandidate, error) {
	in := s.opt.editDocuments
	if !in.File.lengths() && !s.seeded() {
		return nil, in.noLengths()
	}
	form, err := versions.ReadForm(ctx, conn)
	if err != nil {
		return nil, err
	}
	_, from, to := s.uploadWindow()
	held, err := readEditCandidates(ctx, conn, form, editCopy{multiple: s.copy.Multiple, closing: p.closes.ids(), standing: s.editsStanding(), from: from, to: to, lengths: in.File.lengths()})
	if err != nil {
		return nil, fmt.Errorf("the documents that the load may edit: %w", err)
	}
	return held, nil
}

// loadMixEditPlan needs the weights of the uploads, which share the chosen documents with the edits.
func loadMixEditPlan(ctx context.Context, pgURL string, p *mixPools, s *mixSetup, held []editCandidate) error {
	conn, err := openMixListSession(ctx, pgURL)
	if err != nil {
		return err
	}
	defer closeMixListSession(conn)
	form, err := versions.ReadForm(ctx, conn)
	if err != nil {
		return err
	}
	in, edits := s.opt.editDocuments, s.acceptedPerSecond(mixDocumentEditRoute)
	units := in.File.later()
	var wanted editGroups
	for _, u := range units {
		wanted[u.group()] += u.versions
	}
	return settleStandIns(units, held, s.editRates(p, edits, wanted).pace, editableIn(ctx, conn, form), func(choice editChoice) error {
		if err := readEditPlaces(ctx, conn, p, s, choice.standIns); err != nil {
			return fmt.Errorf("the replicas of the documents to edit: %w", err)
		}
		plan := &mixEditPlan{input: in, standIns: choice.standIns, pairs: choice.pairs, units: units, held: editHeldOf(held), multiple: s.opt.multiple()}
		if err := plan.schedule(p, s, edits); err != nil {
			return err
		}
		p.edits = plan
		return nil
	})
}

func (in *editDocumentsInput) noLengths() error {
	return fmt.Errorf("-%s: %s holds no length of production's documents, so only a run on a seed may take it: make the file again with this loadgen's query", editDocumentsFlag, in.Name)
}

func printStandIns(path, pgFile string, rate float64, copies int, stdout io.Writer) error {
	in, err := readEditDocuments(path)
	if err != nil {
		return err
	}
	dsn, err := os.ReadFile(pgFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), editChooseTimeout)
	defer cancel()
	record, refused := tryStandIns(ctx, strings.TrimSpace(string(dsn)), in, rate, copies)
	if record != nil {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	return refused
}

func tryStandIns(ctx context.Context, dsn string, in *editDocumentsInput, rate float64, copies int) (*editDocumentsRecord, error) {
	if !in.File.lengths() {
		return nil, in.noLengths()
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.RuntimeParams["statement_timeout"] = strconv.FormatInt(editChooseTimeout.Milliseconds(), 10)
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	form, err := versions.ReadForm(ctx, conn)
	if err != nil {
		return nil, err
	}
	day := in.File.Hour.UTC().Truncate(24 * time.Hour)
	held, err := readEditCandidates(ctx, conn, form, editCopy{multiple: 1, closing: []string{}, from: day, to: day.Add(24 * time.Hour), lengths: true})
	if err != nil {
		return nil, fmt.Errorf("the documents that the load may edit: %w", err)
	}
	out := &editDocumentsRecord{Held: editHeldOf(held)}
	units, pace := in.File.later(), rate/float64(copies)
	return out, settleStandIns(units, held, editGroups{pace, pace, pace}, editableIn(ctx, conn, form), func(choice editChoice) error {
		plan := &mixEditPlan{input: in, standIns: choice.standIns, pairs: choice.pairs, units: units, held: out.Held, multiple: rate}
		for _, stand := range plan.standIns {
			stand.hourly = pace * stand.versions
		}
		plan.weigh(editGroups{1, 1, 1})
		plan.describe(out)
		return plan.refusal(false)
	})
}

func (s *mixSetup) editsStanding() *time.Time {
	recovery := s.copy.Clone.RecoveryPoint
	if recovery.IsZero() {
		return nil
	}
	at := recovery.Add(time.Duration(s.copy.TimeShiftSeconds * float64(time.Second)))
	return &at
}

func editableIn(ctx context.Context, conn *pgx.Conn, form versions.Form) func(editCandidate) (bool, error) {
	return func(c editCandidate) (bool, error) {
		vs, err := readEditVersions(ctx, conn, form, c.id, mixNewestVersions)
		if err != nil {
			return false, fmt.Errorf("the versions of %s: %w", c.id, err)
		}
		return changes(vs), nil
	}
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

type editCopy struct {
	multiple int
	closing  []string
	standing *time.Time
	from, to time.Time
	lengths  bool
}

func readEditCandidates(ctx context.Context, conn *pgx.Conn, form versions.Form, in editCopy) ([]editCandidate, error) {
	twin := ""
	if in.multiple > 1 {
		twin = ` and exists (select 1 from public.artifacts twin where twin.id = md5(a.id::text || ':1')::uuid)`
	}
	within := mixWithin("v.created_at", in.from, in.to)
	rows, err := conn.Query(ctx, `with editable as materialized (
			select a.id, coalesce(a.issue_key, a.project_key) as owner, a.is_primary as spec, a.issue_key is null as project, `+mixLaterVersions(" and "+within)+` as recent
			from public.artifacts a where `+mixEditable("")+` and `+mixUnmarkedArtifactName+` and a.id::text <> all($1::text[])`+twin+`
		), written as materialized (
			select i.project_key as key, sum(`+form.DocumentSizeOf("v")+`) as size from public.artifact_versions v
			join public.artifacts a on a.id = v.artifact_id join public.issues i on i.key = a.issue_key
			where $3::boolean and a.kind = 'doc' and a.session_id is null and `+within+` and `+form.IsDocument("v")+` group by 1
		), ranked as (select key, least(row_number() over (order by size desc, key), $4::int) as rank from written
		), texts as (select q.id, count(*) as texts from (`+editScopeTexts("editable")+`) q where q.created_at < coalesce($2::timestamptz, 'infinity') group by 1)
		select d.id::text, d.owner, d.spec, d.project, d.recent, coalesce(s.texts, 0), case when $3::boolean then coalesce((
				select length(`+form.TextOf("v")+`) from public.artifact_versions v
				where v.artifact_id = d.id and v.created_at < coalesce($2::timestamptz, 'infinity') and `+form.IsDocument("v")+` order by v.number desc limit 1), 0) else 0 end,
			case when d.project or not $3::boolean then 0 else coalesce(r.rank, $4::int) end
		from editable d
		left join public.issues i on i.key = d.owner and not d.project left join ranked r on r.key = i.project_key left join texts s on s.id = d.id
		order by md5(d.id::text)`, in.closing, in.standing, in.lengths, editOtherProjects)
	if err != nil {
		return nil, err
	}
	closing := map[string]bool{}
	for _, id := range in.closing {
		closing[id] = true
	}
	var out []editCandidate
	var c editCandidate
	_, err = pgx.ForEachRow(rows, []any{&c.id, &c.owner, &c.spec, &c.project, &c.recent, &c.texts, &c.length, &c.rank}, func() error {
		held := make([]bool, max(1, in.multiple))
		for k := range held {
			held[k] = !closing[copyReplicaID(c.id, k)]
		}
		c.crowd = fullestReplica(held)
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
	var wanted editGroups
	for _, stand := range plan.standIns {
		members[stand.group()] = append(members[stand.group()], stand)
		wanted[stand.group()] += stand.versions
	}
	for g := range groups {
		groups[g] = newEditSequence(members[g])
	}
	for g, mount := range map[int]string{editGroupIssue: mixIssueUploadRoute, editGroupProject: mixProjectUploadRoute} {
		for _, kind := range p.weights.of(mount) {
			if kind.name != mixKindNewVersion || kind.write == nil {
				continue
			}
			kind.notSent, kind.pool = editNoStandIn, nil
			if len(members[g]) > 0 {
				kind.notSent, kind.pool = "", editTargets(members[g], kind.spec.hole)
				kind.pool.order = newEditOrder([]*editSequence{newEditSequence(members[g])}, []float64{1})
			}
		}
	}
	rates := s.editRates(p, edits, wanted)
	pool := editTargets(plan.standIns, mixTargetSpecs[mixDocumentEditRoute].hole)
	pool.order = newEditOrder(groups, rates.shares)
	p.targets[mixDocumentEditRoute] = pool
	for _, stand := range plan.standIns {
		stand.hourly = rates.pace[stand.group()] * stand.versions * float64(stand.fullestPlace())
	}
	plan.weigh(rates.hourly)
	return plan.refusal(s.seeded())
}

type editMostVersions struct {
	Planned float64 `json:"planned"`
	Real    float64 `json:"real"`
	Least   float64 `json:"allowed_at_least"`
	Over    int     `json:"documents_over,omitempty"`
}

func (plan *mixEditPlan) weigh(hourly editGroups) {
	var planned [2][]editWeight
	plan.most = editMostVersions{Least: editHourlyFloor}
	for _, stand := range plan.standIns {
		kind := kindIndex(stand.spec)
		planned[kind] = append(planned[kind], editWeight{versions: hourly[stand.group()] * stand.versions, texts: stand.texts, length: stand.length, rank: stand.rank})
		plan.most.Planned = max(plan.most.Planned, stand.hourly)
		if stand.hourly > stand.bound*(1+editHourlySlack) {
			plan.most.Over++
		}
	}
	for _, u := range plan.units {
		plan.most.Real = max(plan.most.Real, u.versions)
	}
	plan.planned = readsByKind(planned, editReadsOf(planned[0]).Versions)
}

func (plan *mixEditPlan) refusal(seeded bool) error {
	production := plan.input.File.reads().Later
	refused := errors.Join(offMean("specs", plan.planned.Specs, production.Specs), offMean("all edited documents", plan.planned.All, production.All))
	if plan.input.File.lengths() {
		refused = errors.Join(refused, offLength("specs", plan.planned.Specs, production.Specs), offLength("all edited documents", plan.planned.All, production.All), offLong(plan.planned.All, production.All))
	}
	if plan.most.Over > 0 && !seeded {
		refused = errors.Join(refused, fmt.Errorf("-%s: %d documents of the copy would get more later versions an hour than their real documents had, and more than %.0f; the most for one is %.0f, against production's %.0f",
			editDocumentsFlag, plan.most.Over, editHourlyFloor, plan.most.Planned, plan.most.Real))
	}
	return refused
}

func (plan *mixEditPlan) worst() []editMatch {
	scale := editScaleOf(plan.units)
	away := func(pair editPair) float64 { return pair.versions * scale.away(pair.unit, pair.standIn) }
	pairs := slices.Clone(plan.pairs)
	slices.SortStableFunc(pairs, func(a, b editPair) int { return cmp.Compare(away(b), away(a)) })
	var out []editMatch
	for _, pair := range pairs[:min(len(pairs), editWorstKept)] {
		out = append(out, editMatch{Versions: pair.versions, Spec: pair.unit.spec, Heavy: pair.unit.heavy, Texts: pair.unit.texts, TextsOff: pair.standIn.texts - pair.unit.texts,
			Length: pair.unit.length, LengthOff: pair.standIn.length - pair.unit.length})
	}
	return out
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

func offLength(of string, planned, production editReads) error {
	off := editLengthOff(planned, production)
	if math.Abs(off) <= editMeanLimit {
		return nil
	}
	return fmt.Errorf("-%s: a new version that the load writes to %s would have %.0f characters on average, %+.0f%% from production's %.0f; the limit is %.0f%%",
		editDocumentsFlag, of, planned.MeanLength, 100*off, production.MeanLength, 100*editMeanLimit)
}

func offLong(planned, production editReads) error {
	if math.Abs(100*(planned.Long-production.Long)) <= editSharePoints {
		return nil
	}
	return fmt.Errorf("-%s: %.1f%% of the new versions that the load writes would have more than %d characters, and %.1f%% of production's have; the limit is %.0f percentage points",
		editDocumentsFlag, 100*planned.Long, editLongLength, 100*production.Long, editSharePoints)
}

func editLengthOff(of, production editReads) float64 {
	if production.Versions == 0 || of.MeanLength == production.MeanLength {
		return 0
	}
	return of.MeanLength/max(production.MeanLength, 1) - 1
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
