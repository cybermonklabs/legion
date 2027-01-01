package main

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const mixBoardMoveRoute = "PATCH /api/v1/issues/{key}"

var mixOneProjectNames = map[string]string{
	mixSpecRoute:      mixSpecRoute + " one-project",
	mixBoardMoveRoute: mixBoardMoveRoute + " board-move",
}

const (
	mixOneProjectGiven       = "given"
	mixOneProjectMostCreates = "most-creates"
)

const (
	mixOneProjectStream      = 0x6f6e6570726f6a
	mixOneProjectFirstMarker = 1 << 40
)

type mixOneProject struct {
	Project    string `json:"project"`
	Source     string `json:"source"`
	Creates    int64  `json:"creates"`
	OpenIssues *int   `json:"open_issues,omitempty"`
}

func (o *mixOneProject) text() string {
	chosen := fmt.Sprintf("which has the most creates in copy.json's write_targets (%d)", o.Creates)
	if o.Source == mixOneProjectGiven {
		chosen = fmt.Sprintf("which the run names and which has %d creates in copy.json's write_targets", o.Creates)
	}
	open := "a number of open issues that only a run reads"
	if o.OpenIssues != nil {
		open = fmt.Sprintf("%d open issues", *o.OpenIssues)
	}
	return fmt.Sprintf("%s, %s, with %s", o.Project, chosen, open)
}

func (c mixChange) addGap() string {
	mount := c.method + " " + c.route
	switch {
	case c.OneProject != nil && (mixOneProjectNames[mount] == "" || c.query != ""):
		return fmt.Sprintf("one-project adds issue creates (%s) or board moves (%s), with no query; give one of the two", mixSpecRoute, mixBoardMoveRoute)
	case c.Share > 0 && c.PerHour > 0:
		return "it gives both share=<f> and per-hour=<n>; give one of them"
	case c.PerHour > 0 && c.OneProject == nil:
		return "per-hour=<n> is a rate of one-project alone; give share=<f>, or add one-project"
	case c.Share == 0 && c.PerHour == 0 && c.OneProject != nil:
		return "one-project needs a rate; give per-hour=<n> or share=<f>"
	case c.Share == 0 && c.PerHour == 0:
		return "an add needs share=<f>"
	}
	return ""
}

func (s *mixSetup) applyPerHour(c mixChange, src, dst *mixEntry, kinds []string) error {
	var days float64
	for _, kind := range kinds {
		days += src.callerDays[kind]
	}
	if days <= 0 {
		return fmt.Errorf("-mix-change %q: %s has no request in the mix to take the callers from; give a source that has some", c.Text, c.Source)
	}
	for _, kind := range kinds {
		part := src.callerDays[kind] / days
		dst.rates[kind] += c.PerHour / time.Hour.Seconds() * cmp.Or(s.opt.share, 1) * part
		dst.perDay += c.PerHour * mixDay.Hours() * part
	}
	return nil
}

func (s *mixSetup) planOneProject() error {
	var lines []*mixChange
	project, text := "", ""
	for i := range s.changes {
		c := &s.changes[i]
		if c.OneProject == nil {
			continue
		}
		lines = append(lines, c)
		text = cmp.Or(text, c.Text)
		switch named := c.OneProject.Project; {
		case named == "" || named == project:
		case project != "":
			return fmt.Errorf("-mix-change %q: another line names the project %s, and a run aims its one-project lines at one; give each line the same key", c.Text, project)
		default:
			project, text = named, c.Text
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if s.opt.phaseCopies > 0 {
		return fmt.Errorf("-mix-change %q: -phase-copies sends the mix's own writes to each replica, so it takes no one-project line; leave the line out", text)
	}
	creates := map[string]int64{}
	for _, t := range s.createTargets[mixBodyTargets[mixSpecRoute]] {
		creates[t.Project] += t.Count
	}
	one := &mixOneProject{Project: project, Source: mixOneProjectGiven}
	if project == "" {
		one.Source = mixOneProjectMostCreates
		for _, p := range sortedKeys(creates) {
			if one.Project == "" || creates[p] > creates[one.Project] {
				one.Project = p
			}
		}
		if one.Project == "" {
			return fmt.Errorf("-mix-change %q: copy.json's write_targets hold no %s, so no project has the most creates; give one-project=<KEY>", text, mixBodyTargets[mixSpecRoute])
		}
	}
	one.Creates = creates[one.Project]
	issues := s.spans[one.Project] * s.copy.Multiple
	if issues == 0 {
		return fmt.Errorf("-mix-change %q: the copy holds no issue of a project %s; give one-project=<KEY> with one of its projects: %s", text, one.Project, strings.Join(s.projects, ", "))
	}
	one.OpenIssues = s.openIssuesOf(one.Project)
	if one.OpenIssues != nil {
		issues = min(issues, *one.OpenIssues)
	}
	for _, c := range lines {
		c.OneProject = one
		switch {
		case c.method+" "+c.route != mixBoardMoveRoute:
		case issues < 2:
			return fmt.Errorf("-mix-change %q: the project %s has %d open issues, and a board move needs two, the one it moves and the one it puts it before; give one-project=<KEY> with a project that has two", c.Text, one.Project, issues)
		case s.pools.read && len(s.pools.board.neighbours) == 0:
			return fmt.Errorf("-mix-change %q: no open issue of the project %s is the first of its rank, so each board move would rewrite a run of equal ranks; give one-project=<KEY> with another project", c.Text, one.Project)
		}
	}
	s.oneProject = one
	return nil
}

func (s *mixSetup) openIssuesOf(project string) *int {
	if s.pools.read {
		return new(len(s.pools.board.open))
	}
	var issues, open int64
	for _, c := range s.copy.Census.IssuesByProjectStatus {
		if c.Project != project {
			continue
		}
		issues += c.Copy
		if c.Status != "done" {
			open += c.Copy
		}
	}
	if issues == 0 {
		return nil
	}
	return new(int(open))
}

func (s *mixSetup) entryProject(e *mixEntry) string {
	if !e.oneProject || s.oneProject == nil {
		return ""
	}
	return s.oneProject.Project
}

type mixBoardIssues struct{ open, neighbours []string }

func loadMixBoardIssues(ctx context.Context, conn *pgx.Conn, listText mixListText, project string) (mixBoardIssues, error) {
	var b mixBoardIssues
	rows, err := conn.Query(ctx, listText.of(`select i.key, not exists (select 1 from public.issues o where o.rank = i.rank
			and (o.created_at, o.key collate "C") < (i.created_at, i.key collate "C"))
		from public.issues i where i.project_key = $1 and i.closed_at is null and `+mixSharedTokenIssue+` order by md5(i.key)`), project)
	if err != nil {
		return b, err
	}
	var key string
	var first bool
	_, err = pgx.ForEachRow(rows, []any{&key, &first}, func() error {
		b.open = append(b.open, key)
		if first {
			b.neighbours = append(b.neighbours, key)
		}
		return nil
	})
	return b, err
}

func (s *mixSetup) drawBoardMove(r *rand.Rand) (moved, neighbour string) {
	if s.pools.dry {
		project := s.oneProject.Project
		issues := s.spans[project] * s.copy.Multiple
		i, j := r.IntN(issues), r.IntN(issues-1)
		if j >= i {
			j++
		}
		return project + "-" + strconv.Itoa(j+1), project + "-" + strconv.Itoa(i+1)
	}
	b := s.pools.board
	neighbour = b.neighbours[r.IntN(len(b.neighbours))]
	last := len(b.open) - 1
	if moved = b.open[r.IntN(last)]; moved == neighbour {
		moved = b.open[last]
	}
	return moved, neighbour
}

func boardMoveTarget(moved, neighbour string) *mixTarget {
	return &mixTarget{key: moved, body: map[string]any{"rank": map[string]any{"before": neighbour}}}
}

func genBoardMove(s *mixSetup, _ *mixEntry, _ *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(targetBody(in.target), in.session), s.oneProject.Project
}

func genOneProjectCreate(s *mixSetup, _ *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	project := s.oneProject.Project
	var spec string
	if n := uint64(len(s.pools.specs)); n > 0 {
		spec = s.pools.specs[n-1-(s.pools.lineSpecNext.Add(1)-1)%n]
	} else {
		spec = s.specText(r, in.marker)
	}
	return mixActor(map[string]any{"project": project, "title": s.text(r, in.marker, 40), "spec": spec, "force": true}, in.session), project
}

func (e *mixEntry) plannedCorrelation() mixCorrelation {
	switch {
	case e.closes:
		return correlateClose
	case e.oneProject && e.Method+" "+e.Route == mixBoardMoveRoute:
		return correlateBoardMove
	}
	return entryCorrelationOf(e.Method, e.Route)
}

func (e *mixEntry) bodyGen() mixBodyGen {
	switch {
	case e.closes:
		return genClose
	case !e.oneProject:
		return mixBodyGens[e.Method+" "+e.Route]
	case e.correlation == correlateBoardMove:
		return genBoardMove
	}
	return genOneProjectCreate
}

func (e *mixEntry) eventType() string {
	if e.correlation == correlateBoardMove || e.closes {
		return ""
	}
	return mixWriteEventType[e.Method+" "+e.Route]
}

func newOneProjectDrawer(s *mixSetup, ids []string, nonce int64) *mixDrawer {
	marker := int64(mixOneProjectFirstMarker)
	return newEntryDrawer(s, true, ids, nonce, func() int64 { marker++; return marker })
}
