package main

import (
	"encoding/csv"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var moveSubjectOrder = []string{
	"platform", "access", "github", "search", "graph", "inbox", "issues", "asks",
	"conversations", "documents", "legion", "checks", "delivery", "going", "usecases",
}

type movePlacementKey struct {
	file string
	name string
}

type movePlacement struct {
	key   movePlacementKey
	owner string
	fixed bool
	line  int
	used  bool
	// uses is what a numbered row (`_#2=judgeAsk`, `_#1=PUT /api/v2/asks/{id}/state`) says its
	// declaration names: an identifier or the value of a string literal. A number alone counts
	// position in the file, which an added or removed declaration shifts.
	uses      string
	source    string
	anonymous []string
	matched   []string
}

type movePlanDiagnostics struct {
	Warnings []string
	Blockers []string
}

func (d *movePlanDiagnostics) Error() string {
	return strings.Join(slices.Concat(d.Blockers, d.Warnings), "\n")
}

type moveUnit struct {
	members    []*decl
	owners     map[string]bool
	fixed      string
	registers  bool
	unresolved bool
	wrapper    bool
	place      string
	// rows are the placement rows that label a member with a subject.
	rows []*movePlacement
	// promotedBy is the use that made closeMoveDependencies move the unit to core.
	promotedBy *moveEdge
}

type moveEdge struct {
	from *moveUnit
	to   *moveUnit
	d    *decl
	use  *decl
}

func planMoves(p *pkg, placements io.Reader, subjects []string) (map[*decl]string, error) {
	plan, warnings, err := planMovesWithDiagnostics(p, placements, subjects)
	if diagnostics, ok := err.(*movePlanDiagnostics); ok {
		diagnostics.Warnings = warnings
		return plan, diagnostics
	}
	if err == nil && len(warnings) != 0 {
		return plan, &movePlanDiagnostics{Warnings: warnings}
	}
	return plan, err
}

func planMovesWithDiagnostics(p *pkg, placements io.Reader, subjects []string) (map[*decl]string, []string, error) {
	ranks := make(map[string]int, len(moveSubjectOrder)+3)
	ranks["core"] = 0
	for i, subject := range moveSubjectOrder {
		ranks[subject] = 2*i + 3
	}
	ranks["api"] = 2*len(moveSubjectOrder) + 3
	ranks["app"] = ranks["api"] + 1
	source := p.sourceLabel()
	selected := map[string]bool{"core": true, "api": true}
	for _, subject := range subjects {
		owner := moveOwner(subject)
		if !addMoveRank(ranks, owner) {
			return nil, nil, fmt.Errorf("unknown move subject %q", subject)
		}
		selected[owner] = true
	}
	table, err := readMovePlacements(placements, ranks)
	if err != nil {
		return nil, nil, err
	}
	study := false
	for _, row := range table {
		if row.source == "" {
			continue
		}
		if row.source != source {
			return nil, nil, fmt.Errorf("placement row %d describes %s, but the move starts in %s", row.line, row.source, source)
		}
		study = true
	}

	units, unitOf, bridgeWarnings := groupMoveDecls(p, !study)
	names := movePlacementNames(p)
	warnings := bridgeWarnings
	var blockers []string
	for _, unit := range units {
		for _, d := range unit.members {
			unit.registers = unit.registers || p.registersMoveRoute(d)
			if d.kind == "type" && d.name() == p.serverName() {
				unit.fixed = "core"
				if source == "api" && filepath.Base(d.file.name) == "server_embedding.go" {
					unit.fixed = "api"
					unit.wrapper = p.serverWrapper(d) != nil
				}
			}
			if !study && isTestBridge(d) && p.testBridgeUsesServer(d) {
				unit.fixed = source
			}
			key := movePlacementKey{filepath.Base(d.file.name), d.name()}
			if d.name() == "_" && table[key] != nil && table[key].source != "" && !slices.Contains(names[d], "_") {
				names[d] = append(names[d], "_")
			}
			for _, name := range names[d] {
				row := table[movePlacementKey{filepath.Base(d.file.name), name}]
				if row == nil {
					continue
				}
				row.used = true
				if row.uses != "" && !declNames(d, row.uses) {
					blockers = append(blockers, fmt.Sprintf("placement row %d: %s:%s does not name %s, so the numbering moved since the row was written", row.line, filepath.Base(d.file.name), name, row.uses))
					continue
				}
				if row.fixed {
					fixed := row.owner
					if len(row.anonymous) != 0 {
						var err error
						fixed, err = studyAnonymousOwner(d, row, table)
						if err != nil {
							blockers = append(blockers, err.Error())
							continue
						}
						row.matched = append(row.matched, fixed)
					}
					if fixed == "app" && !selected["app"] && row.source == "" {
						fixed = source
					}
					if unit.fixed != "" && unit.fixed != fixed {
						blockers = append(blockers, fmt.Sprintf("placement conflict in unit %s: %s and %s (at %s)", moveLocation(unit.members[0]), unit.fixed, fixed, moveLocation(d)))
					} else {
						unit.fixed = fixed
					}
				} else if row.owner != "" {
					unit.owners[row.owner] = true
					unit.rows = append(unit.rows, row)
				}
			}
		}
		if unit.fixed == "" && len(unit.owners) == 0 {
			if study {
				unit.fixed = source
			} else {
				unit.unresolved = true
			}
		}
	}

	edges, graphErrors := moveEdges(p, unitOf)
	blockers = append(blockers, graphErrors...)
	if !study {
		inferMoveOwners(p, units, unitOf, edges, ranks)
	}
	for _, unit := range units {
		unit.place = initialMovePlace(unit, selected, source)
		if unit.registers && unit.place == "core" {
			blockers = append(blockers, fmt.Sprintf("route registration cannot be placed in core: %s", moveLocation(unit.members[0])))
		}
	}
	closeMoveDependencies(edges, ranks)
	warnings = append(warnings, coreLabelWarnings(units)...)
	for _, edge := range edges {
		// The api server that wraps core.Server is the receiver of every route method. A method
		// that moves keeps its receiver and names only: it becomes a method of its own package's
		// Server, which wraps the same core.Server.
		if edge.to.wrapper {
			continue
		}
		if ranks[edge.from.place] < ranks[edge.to.place] {
			blockers = append(blockers, fmt.Sprintf("upward dependency: %s (%s) uses %s (%s)", moveLocation(edge.d), edge.from.place, moveLocation(edge.use), edge.to.place))
		}
	}

	plan := make(map[*decl]string, len(p.decls))
	for _, d := range p.decls {
		unit := unitOf[d]
		if unit == nil {
			plan[d] = source
			continue
		}
		plan[d] = unit.place
		switch {
		case unit.registers && unit.fixed == "" && (unit.owners["core"] || len(unit.owners) != 1):
			warnings = append(warnings, fmt.Sprintf("route registration retained in %s without a single subject: %s (candidates %v)", source, moveLocation(d), sorted(unit.owners)))
		case unit.unresolved && unit.place == source && len(unit.owners) == 0:
			warnings = append(warnings, fmt.Sprintf("unplaced declaration retained in %s: %s", source, moveLocation(d)))
		}
	}
	blockers = append(blockers, wrapperFieldBlockers(p, plan)...)
	for key, row := range table {
		if !row.used {
			warnings = append(warnings, fmt.Sprintf("placement row %d absent from current program: %s:%s (%s)", row.line, key.file, key.name, row.owner))
		}
		if row.used && len(row.anonymous) != 0 && !slices.Equal(slices.Sorted(slices.Values(row.anonymous)), slices.Sorted(slices.Values(row.matched))) {
			blockers = append(blockers, fmt.Sprintf("%s:%s: table names %v, typed declarations resolve to %v", key.file, key.name, row.anonymous, row.matched))
		}
	}
	slices.Sort(warnings)
	slices.Sort(blockers)
	if len(blockers) != 0 {
		return plan, warnings, &movePlanDiagnostics{Blockers: slices.Compact(blockers)}
	}
	return plan, warnings, nil
}

func moveOwner(label string) string {
	switch label = strings.ToLower(strings.TrimSpace(label)); label {
	case "agents", "me", "projects":
		return "access"
	case "references":
		return "graph"
	case "startup", "background", "startup/background":
		return "app"
	default:
		return strings.TrimPrefix(label, "api/")
	}
}

func validMovePackage(label string) bool {
	parent, leaf, nested := strings.Cut(label, "/")
	return token.IsIdentifier(parent) && parent != "_" &&
		(!nested || token.IsIdentifier(leaf) && leaf != "_")
}

func addMoveRank(ranks map[string]int, label string) bool {
	if _, ok := ranks[label]; ok {
		return true
	}
	parent, _, nested := strings.Cut(label, "/")
	rank, known := ranks[parent]
	if !nested || !known || parent == "api" || parent == "app" || !validMovePackage(label) {
		return false
	}
	if parent == "core" {
		ranks[label] = 1
	} else {
		ranks[label] = rank - 1
	}
	return true
}

func studyAnonymousOwner(d *decl, row *movePlacement, table map[movePlacementKey]*movePlacement) (string, error) {
	if !slices.ContainsFunc(row.anonymous, func(owner string) bool { return owner != row.owner }) {
		return row.owner, nil
	}
	owners := map[string]bool{}
	for use := range d.uses {
		if use.kind != "method" && use.kind != "func" {
			continue
		}
		placement := table[movePlacementKey{filepath.Base(use.file.name), use.name()}]
		if placement != nil && slices.Contains(row.anonymous, placement.owner) {
			owners[placement.owner] = true
		}
	}
	if len(owners) == 1 {
		for owner := range owners {
			return owner, nil
		}
	}
	return "", fmt.Errorf("%s:%s: cannot resolve anonymous registration among %v from its typed dependencies", d.file.name, d.name(), row.anonymous)
}

func readMovePlacements(input io.Reader, ranks map[string]int) (map[movePlacementKey]*movePlacement, error) {
	reader := csv.NewReader(input)
	reader.Comma = '\t'
	reader.FieldsPerRecord = -1
	table := map[movePlacementKey]*movePlacement{}
	fileColumn, nameColumn, sourceColumn, column := 0, 1, -1, 2
	for {
		fields, err := reader.Read()
		if err == io.EOF {
			return table, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read placements: %w", err)
		}
		line, _ := reader.FieldPos(0)
		if len(fields) == 1 && (strings.TrimSpace(fields[0]) == "" || strings.HasPrefix(fields[0], "File ") || strings.HasPrefix(fields[0], "Document token:")) {
			continue
		}
		if len(fields) >= 4 && fields[0] == "declaration" && fields[1] == "file" &&
			fields[2] == "today's package" && fields[3] == "proposed package" {
			fileColumn, nameColumn, sourceColumn, column = 1, 0, 2, 3
			continue
		}
		if len(fields) >= 3 && fields[0] == "file" && fields[1] == "name" {
			fileColumn, nameColumn, sourceColumn = 0, 1, -1
			column = slices.Index(fields, "package")
			if column < 2 {
				return nil, fmt.Errorf("placement row %d has no package column", line)
			}
			continue
		}
		if len(fields) <= column {
			return nil, fmt.Errorf("placement row %d has no package value", line)
		}
		key := movePlacementKey{filepath.Base(strings.TrimSpace(fields[fileColumn])), strings.TrimSpace(fields[nameColumn])}
		name, uses, _ := strings.Cut(key.name, "=")
		key.name = name
		if key.file == "." || key.name == "" {
			return nil, fmt.Errorf("placement row %d needs a file and declaration name", line)
		}
		if numberedPlacementName(key.name) && strings.TrimSpace(uses) == "" {
			return nil, fmt.Errorf("placement row %d places %s:%s by its number alone; write %s=<a name or string that declaration holds>", line, key.file, key.name, key.name)
		}
		label := strings.TrimSpace(fields[column])
		fixed := strings.HasPrefix(label, "!")
		owner := moveOwner(strings.TrimPrefix(label, "!"))
		source := ""
		if sourceColumn >= 0 {
			source = moveOwner(fields[sourceColumn])
			if source != "api" && source != "core" {
				return nil, fmt.Errorf("placement row %d has unknown source %q", line, fields[sourceColumn])
			}
			fixed = true
		}
		switch owner {
		case "unreached", "misc":
			owner = ""
		case "api", "app":
			fixed = true
		}
		if !addMoveRank(ranks, owner) && (fixed || label != "unreached" && label != "misc") {
			return nil, fmt.Errorf("placement row %d has unknown package %q", line, label)
		}
		if fixed && source == "" && owner != "api" && owner != "core" && owner != "app" {
			return nil, fmt.Errorf("placement row %d cannot pin a subject package", line)
		}
		if source != "" && key.name == "_" {
			if old := table[key]; old != nil {
				old.anonymous = append(old.anonymous, owner)
				continue
			}
			table[key] = &movePlacement{key: key, owner: owner, fixed: true, line: line, source: source, anonymous: []string{owner}}
			continue
		}
		if old := table[key]; old != nil && old.fixed == fixed && old.owner != owner {
			return nil, fmt.Errorf("placement rows %d and %d disagree for %s:%s", old.line, line, key.file, key.name)
		}
		if old := table[key]; old == nil || fixed || !old.fixed {
			table[key] = &movePlacement{key: key, owner: owner, fixed: fixed, line: line, uses: uses, source: source}
		}
	}
}

// numberedPlacementName says whether a placement row's name counts position (`_#2`, `init#1`), the
// form that movePlacementNames gives declarations whose name repeats in one file.
func numberedPlacementName(name string) bool {
	_, number, ok := strings.Cut(name, "#")
	return ok && number != "" && strings.Trim(number, "0123456789") == ""
}

// declNames says whether the source of d holds the identifier name or a string literal whose value is name.
func declNames(d *decl, name string) bool {
	if d.node == nil {
		return false
	}
	found := false
	ast.Inspect(d.node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			found = found || n.Name == name
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				value, err := strconv.Unquote(n.Value)
				found = found || err == nil && value == name
			}
		}
		return !found
	})
	return found
}

func isMoveTest(d *decl) bool {
	return d.kind == "test" || d.file.kind == "test" || d.file.kind == "xtest" || strings.HasSuffix(d.file.name, "_test.go")
}

func groupMoveDecls(p *pkg, legacyBridges bool) ([]*moveUnit, map[*decl]*moveUnit, []string) {
	parent := map[*decl]*decl{}
	var root func(*decl) *decl
	root = func(d *decl) *decl {
		if parent[d] != d {
			parent[d] = root(parent[d])
		}
		return parent[d]
	}
	types := map[string]*decl{}
	for _, d := range p.decls {
		if isMoveTest(d) {
			continue
		}
		parent[d] = d
		if d.kind == "type" {
			types[d.name()] = d
		}
	}
	constGroup := map[*ast.GenDecl]*decl{}
	for _, d := range p.decls {
		if parent[d] == nil {
			continue
		}
		if d.kind == "method" && d.recv != p.serverName() && types[d.recv] != nil {
			parent[root(d)] = root(types[d.recv])
		}
		if d.kind == "const" && d.group != nil && countsLines(d.group) {
			if first := constGroup[d.group]; first != nil {
				parent[root(d)] = root(first)
			} else {
				constGroup[d.group] = d
			}
		}
	}
	var warnings []string
	for _, d := range p.decls {
		if !legacyBridges || !isTestBridge(d) || parent[d] == nil || p.testBridgeUsesServer(d) {
			continue
		}
		target := p.testBridgeTarget(d)
		if target == nil {
			warnings = append(warnings, fmt.Sprintf("test bridge has no single target: %s", moveLocation(d)))
			continue
		}
		parent[root(d)] = root(target)
	}
	var units []*moveUnit
	unitOf := map[*decl]*moveUnit{}
	for _, d := range p.decls {
		if parent[d] == nil {
			continue
		}
		first := root(d)
		unit := unitOf[first]
		if unit == nil {
			unit = &moveUnit{owners: map[string]bool{}}
			units = append(units, unit)
			unitOf[first] = unit
		}
		unit.members = append(unit.members, d)
		unitOf[d] = unit
	}
	return units, unitOf, warnings
}

func movePlacementNames(p *pkg) map[*decl][]string {
	counts := map[movePlacementKey]int{}
	for _, d := range p.decls {
		if !isMoveTest(d) {
			counts[movePlacementKey{filepath.Base(d.file.name), d.name()}]++
		}
	}
	occurrences := map[movePlacementKey]int{}
	names := map[*decl][]string{}
	for _, d := range p.decls {
		if isMoveTest(d) {
			continue
		}
		name := d.name()
		key := movePlacementKey{filepath.Base(d.file.name), name}
		if counts[key] > 1 || name == "_" || d.kind == "init" {
			occurrences[key]++
			names[d] = append(names[d], fmt.Sprintf("%s#%d", name, occurrences[key]))
		}
		if counts[key] == 1 {
			names[d] = append(names[d], name)
		}
		if d.recv == "" && len(d.names) > 1 {
			for _, member := range d.names {
				if member != "_" {
					names[d] = append(names[d], member)
				}
			}
		}
	}
	return names
}

func (p *pkg) registersMoveRoute(d *decl) bool {
	if d.kind != "var" {
		return false
	}
	node := d.node
	if group, ok := node.(*ast.GenDecl); ok && len(group.Specs) == 1 {
		node = group.Specs[0]
	}
	spec, ok := node.(*ast.ValueSpec)
	if !ok {
		return false
	}
	for _, value := range spec.Values {
		call, ok := ast.Unparen(value).(*ast.CallExpr)
		if !ok {
			continue
		}
		var id *ast.Ident
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			id = fun
		case *ast.SelectorExpr:
			id = fun.Sel
		}
		fn, _ := p.info.Uses[id].(*types.Func)
		if fn == nil || fn.Pkg() == nil || fn.Parent() != fn.Pkg().Scope() {
			continue
		}
		switch fn.Pkg().Path() {
		case p.apiPath():
			if fn.Name() == "declareRoute" || fn.Name() == "declareRow" {
				return true
			}
		case p.apiPath() + "/core":
			if fn.Name() == "DeclareRoute" || fn.Name() == "DeclareRow" {
				return true
			}
		}
	}
	return false
}

func moveEdges(p *pkg, unitOf map[*decl]*moveUnit) ([]moveEdge, []string) {
	var edges []moveEdge
	var blockers []string
	for _, d := range p.decls {
		from := unitOf[d]
		if from == nil || p.isRefusalForwardList(d) {
			continue
		}
		for use := range d.uses {
			to := unitOf[use]
			switch {
			case isMoveTest(use):
				blockers = append(blockers, fmt.Sprintf("program declaration %s uses test declaration %s", moveLocation(d), moveLocation(use)))
			case to == nil:
				blockers = append(blockers, fmt.Sprintf("graph reference has no program declaration: %s uses %s", moveLocation(d), moveLocation(use)))
			case to != from:
				edges = append(edges, moveEdge{from: from, to: to, d: d, use: use})
			}
		}
	}
	return edges, blockers
}

func inferMoveOwners(p *pkg, units []*moveUnit, unitOf map[*decl]*moveUnit, edges []moveEdge, ranks map[string]int) {
	users := moveSubjectUsers(units, edges, ranks)
	inferredRoute := false
	for _, unit := range units {
		if unit.unresolved && unit.registers {
			for _, d := range unit.members {
				addMoveRouteOwners(p, d, unit, unitOf, users)
			}
			inferredRoute = inferredRoute || len(unit.owners) == 1
		}
	}
	if inferredRoute {
		users = moveSubjectUsers(units, edges, ranks)
	}
	consumers := map[*moveUnit]map[string]bool{}
	for _, edge := range edges {
		if len(users[edge.from]) != 0 && !edge.to.registers && edge.to.fixed == "" {
			addMoveOwners(consumers, edge.to, users[edge.from])
		}
	}
	for _, unit := range units {
		if unit.unresolved && !unit.registers {
			maps.Copy(unit.owners, users[unit])
		}
		if len(consumers[unit]) > 1 {
			unit.owners["core"] = true
		}
	}
}

func addMoveRouteOwners(p *pkg, d *decl, unit *moveUnit, unitOf map[*decl]*moveUnit, users map[*moveUnit]map[string]bool) {
	if p.info == nil || d.node == nil {
		return
	}
	ast.Inspect(d.node, func(n ast.Node) bool {
		literal, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		t, ok := types.Unalias(p.info.TypeOf(literal)).(*types.Named)
		if !ok || !p.moveRouteType(t.Obj()) {
			return true
		}
		for _, element := range literal.Elts {
			field, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			name, ok := field.Key.(*ast.Ident)
			if !ok || name.Name != "Handler" {
				continue
			}
			ast.Inspect(field.Value, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || p.info.Uses[id] == nil {
					return true
				}
				if use := p.declOf(p.info.Uses[id]); use != nil && d.uses[use] {
					maps.Copy(unit.owners, users[unitOf[use]])
				}
				return true
			})
		}
		return false
	})
}

func (p *pkg) moveRouteType(name *types.TypeName) bool {
	if name.Pkg() == nil {
		return false
	}
	switch name.Pkg().Path() {
	case p.apiPath():
		return name.Name() == "routeDecl" || name.Name() == "routeRow"
	case p.apiPath() + "/core":
		return name.Name() == "RouteDecl" || name.Name() == "RouteRow"
	default:
		return false
	}
}

func moveSubjectUsers(units []*moveUnit, edges []moveEdge, ranks map[string]int) map[*moveUnit]map[string]bool {
	users := moveSubjectOwners(units, ranks)
	for changed := true; changed; {
		changed = false
		for _, edge := range edges {
			if edge.to.unresolved && !edge.to.registers && len(users[edge.from]) != 0 && addMoveOwners(users, edge.to, users[edge.from]) {
				changed = true
			}
		}
	}
	return users
}

func moveSubjectOwners(units []*moveUnit, ranks map[string]int) map[*moveUnit]map[string]bool {
	owners := map[*moveUnit]map[string]bool{}
	for _, unit := range units {
		if unit.fixed != "" || unit.owners["core"] || unit.registers && len(unit.owners) != 1 {
			continue
		}
		for owner := range unit.owners {
			if ranks["core"] < ranks[owner] && ranks[owner] < ranks["api"] {
				if owners[unit] == nil {
					owners[unit] = map[string]bool{}
				}
				owners[unit][owner] = true
			}
		}
	}
	return owners
}

func addMoveOwners(all map[*moveUnit]map[string]bool, unit *moveUnit, owners map[string]bool) bool {
	if all[unit] == nil {
		all[unit] = map[string]bool{}
	}
	before := len(all[unit])
	maps.Copy(all[unit], owners)
	return len(all[unit]) != before
}

func initialMovePlace(unit *moveUnit, selected map[string]bool, source string) string {
	if unit.fixed != "" {
		return unit.fixed
	}
	if unit.registers && (unit.owners["core"] || len(unit.owners) != 1) {
		return source
	}
	if unit.owners["core"] || len(unit.owners) > 1 {
		return "core"
	}
	for owner := range unit.owners {
		if selected[owner] {
			return owner
		}
	}
	return source
}

func closeMoveDependencies(edges []moveEdge, ranks map[string]int) {
	for changed := true; changed; {
		changed = false
		for i, edge := range edges {
			if ranks[edge.from.place] < ranks[edge.to.place] && edge.to.fixed == "" && !edge.to.registers {
				edge.to.place = "core"
				edge.to.promotedBy = &edges[i]
				changed = true
			}
		}
	}
}

// coreLabelWarnings names each placement row whose subject label lost to core: a lower subject
// uses the declaration, so closeMoveDependencies moved it, or several subjects use it. The row
// then does not decide where its declaration goes, and whoever wrote the row must know.
func coreLabelWarnings(units []*moveUnit) []string {
	var warnings []string
	for _, unit := range units {
		if unit.place != "core" {
			continue
		}
		for _, row := range unit.rows {
			if row.owner == "core" {
				continue
			}
			cause := fmt.Sprintf("its owners are %v", sorted(unit.owners))
			if edge := unit.promotedBy; edge != nil {
				cause = fmt.Sprintf("%s (%s) uses %s", moveLocation(edge.d), edge.from.place, moveLocation(edge.use))
			}
			warnings = append(warnings, fmt.Sprintf("placement row %d labels %s:%s %s, but it goes to core: %s", row.line, row.key.file, row.key.name, row.owner, cause))
		}
	}
	return warnings
}

func moveLocation(d *decl) string {
	return filepath.Base(d.file.name) + ":" + d.name()
}

// serverWrapper returns the struct of the api server when an earlier move left it as a wrapper of
// core.Server, and nil otherwise.
func (p *pkg) serverWrapper(d *decl) *types.Struct {
	obj, ok := p.types.Scope().Lookup("server").(*types.TypeName)
	if !ok || d == nil || p.declOf(obj) != d {
		return nil
	}
	shape, ok := obj.Type().Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for i := range shape.NumFields() {
		if field := shape.Field(i); field.Embedded() && p.coreServerPointer(field.Type()) {
			return shape
		}
	}
	return nil
}

// coreServerPointer says whether t is *core.Server of this package's core.
func (p *pkg) coreServerPointer(t types.Type) bool {
	ptr, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "Server" && named.Obj().Pkg().Path() == p.apiPath()+"/core"
}

// wrapperFieldBlockers refuses a moved declaration that reads a field the api server declares
// beside the core.Server it wraps: outside api a server is a core.Server or a subject's Server,
// and neither holds that field.
func wrapperFieldBlockers(p *pkg, plan map[*decl]string) []string {
	var shape *types.Struct
	for _, d := range p.decls {
		if d.kind == "type" && d.name() == "server" {
			shape = p.serverWrapper(d)
		}
	}
	if shape == nil {
		return nil
	}
	own := map[types.Object]bool{}
	for i := range shape.NumFields() {
		if field := shape.Field(i); !field.Embedded() {
			own[field] = true
		}
	}
	var blockers []string
	for _, d := range p.decls {
		if isMoveTest(d) || d.node == nil || plan[d] == "api" {
			continue
		}
		ast.Inspect(d.node, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if s := p.info.Selections[sel]; s != nil && s.Kind() == types.FieldVal && own[s.Obj()] {
				blockers = append(blockers, fmt.Sprintf("%s (%s) uses the api server field %s", moveLocation(d), plan[d], s.Obj().Name()))
			}
			return true
		})
	}
	return blockers
}
