package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	plainStampStart = "<<plain>>\n"
	plainStampEnd   = "\nend plain;\n"
	// plainStampMark is the owner that a marked stamp gives each row that its full way judges.
	plainStampMark = "the full way"
	plainSecond    = " and p.target_project_keys = '{}'"
	plainTarget    = "array[target_project]"
)

// plainControls are the forms with a fault, by what each lacks.
var plainControls = map[string]string{
	"unguarded": "the question on second projects",
	"own_alone": "the project of the item that a row names",
	"swapped":   "the right search for an address and for an id",
}

// twoSearches is a statement that a stamp has once for an artifact's address and once for its id (eachSearch).
var twoSearches = regexp.MustCompile(`(?s)  if strpos\(t\.(\w+), '/'\) > 0 then\n(.*?)  else\n.*?  end if;\n`)

// withOneSearch is stamp with one condition for an artifact's address and its id.
func withOneSearch(stamp string) string {
	return twoSearches.ReplaceAllStringFunc(stamp, func(found string) string {
		parts := twoSearches.FindStringSubmatch(found)
		return strings.ReplaceAll(parts[2], "(p.ref_key = t."+parts[1]+")", "((p.ref_key = t."+parts[1]+" or p.id::text = t."+parts[1]+"))")
	})
}

// plainStampForms are the function of a stamp with its full way alone, as it is, with a mark on each row that takes the
// full way, with one search for an artifact's address and its id, and with the faults of plainControls.
func plainStampForms(t *testing.T, name string) map[string]string {
	t.Helper()
	stamp, err := RowSecurityClasses.stampSQL(name)
	if err != nil {
		t.Fatal(err)
	}
	stamp = stamp[:strings.Index(stamp, "\n$$;\n")+len("\n$$;\n")]
	start, end := strings.Index(stamp, plainStampStart), strings.Index(stamp, plainStampEnd)+len(plainStampEnd)
	if start < 0 || end < start {
		t.Fatalf("the stamp of %s has no short way", name)
	}
	short := stamp[start:end]
	unasked := strings.ReplaceAll(short, plainSecond, "")
	if unasked == short {
		t.Fatalf("the short way of the stamp of %s does not ask for second projects", name)
	}
	oneProject := strings.ReplaceAll(short, plainTarget, "array[own_project]")
	if oneProject == short {
		t.Fatalf("the short way of the stamp of %s gives no target", name)
	}
	if !twoSearches.MatchString(short) || !twoSearches.MatchString(stamp[end:]) {
		t.Fatalf("a way of the stamp of %s does not search for an artifact's address and its id apart", name)
	}
	return map[string]string{
		"full":       stamp[:start] + stamp[end:],
		"as_built":   stamp,
		"marked":     stamp[:end] + "new.owner := '" + plainStampMark + "';\nreturn new;\n" + stamp[end:],
		"one_search": withOneSearch(stamp),
		"unguarded":  stamp[:start] + unasked + stamp[end:],
		"own_alone":  stamp[:start] + oneProject + stamp[end:],
		"swapped":    strings.ReplaceAll(stamp, ", '/') > 0 then", ", '/') = 0 then"),
	}
}

// plainEnd is one row that a link can name, and the project that the item, its node and its workflow node give a stamp
// that reads them. It is empty for a row that the short way may not use. beside is the node for a stamp that reads the item
// too, and the item's project where that stamp needs no node. nothing marks a name that no artifact has.
type plainEnd struct {
	name, kind, id               string
	item, node, beside, workflow string
	nothing                      bool
}

// linked is whether the comparison writes a link between two ends. The names that no artifact has all read alike, so each
// meets only the ends whose item and node hold one project.
func (e plainEnd) linked(to plainEnd) bool {
	plain := func(end plainEnd) bool { return end.item != "" && end.item == end.node }
	switch {
	case e.nothing:
		return plain(to) || to.kind == ""
	case to.nothing:
		return plain(e)
	}
	return true
}

// plainKeys are the stored keys of an item and of its node. A nil one is not filled.
type plainKeys struct {
	project, owner, parties, seconds, ownerRequired any
	state, visibility                               string
	withoutNode, withoutItem                        bool
}

func (k plainKeys) end(name, kind, id string) plainEnd {
	end := plainEnd{name: name, kind: kind, id: id}
	project, filled := k.project.(string)
	if !filled || k.owner != nil {
		return end
	}
	seconds, known := k.seconds.([]string)
	alone := known && len(seconds) == 0 && k.ownerRequired == false
	if alone && !k.withoutItem {
		end.item = project
	}
	if k.withoutNode || k.state != "" || k.visibility != "" {
		return end
	}
	if alone {
		end.node, end.beside = project, project
	}
	// A workflow node holds no second project.
	end.workflow = project
	return end
}

// seedPlainEnds stores the ends of every kind of link, each with one reason for the full way or with none.
func seedPlainEnds(t *testing.T, database *Store) []plainEnd {
	t.Helper()
	for _, project := range []string{"PLAIN", "OTHER"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project, "number": 1})
	}
	none := []string{}
	plain := func(project string) plainKeys {
		return plainKeys{project: project, seconds: none, ownerRequired: false}
	}
	node := func(kind, id string, keys plainKeys) {
		state, visibility := "live", "project"
		if keys.state != "" {
			state = keys.state
		}
		if keys.visibility != "" {
			visibility = keys.visibility
		}
		for _, table := range []string{"graph_nodes", "workflow_nodes"} {
			row := map[string]any{"kind": kind, "id": id, "state": state, "visibility": visibility, "owner": keys.owner}
			if table == "graph_nodes" {
				row["subject_project"], row["subject_parties"] = keys.project, keys.parties
				row["target_project_keys"], row["target_owner_required"], row["target_parties"] = keys.seconds, keys.ownerRequired, none
			} else {
				row["project_key"], row["parties"] = keys.project, keys.parties
			}
			plant(t, database, table, row)
		}
	}
	var ends []plainEnd
	message := func(name, id string, keys plainKeys) {
		if !keys.withoutItem {
			plant(t, database, "messages", map[string]any{"id": id, "issue_key": "PLAIN-1", "project_key": keys.project, "owner": keys.owner,
				"parties": keys.parties, "target_project_keys": keys.seconds, "target_owner_required": keys.ownerRequired, "target_parties": none})
		}
		if !keys.withoutNode {
			node("message", id, keys)
		}
		ends = append(ends, keys.end(name, "message", id))
	}
	// The artifact holds the keys of item, and its node those of itsNode. A row can name the artifact by its id, which no node
	// has.
	artifact := func(name, id, slug string, item, itsNode plainKeys) {
		address := "PLAIN-1/" + slug
		plant(t, database, "artifacts", map[string]any{"id": id, "kind": "doc", "issue_key": "PLAIN-1", "project_key": "PLAIN", "slug": slug, "ref_key": address,
			"subject_project": item.project, "owner": item.owner, "parties": item.parties})
		byAddress, byID := itsNode.end(name, "artifact", address), plainEnd{name: name + " by its id", kind: "artifact", id: id}
		byAddress.item = item.end(name, "artifact", address).item
		byID.item, byID.beside = byAddress.item, byAddress.item
		if itsNode.withoutNode {
			byAddress.beside = byAddress.item
		} else {
			node("artifact", address, itsNode)
		}
		ends = append(ends, byAddress, byID)
	}
	document := func(name, id, slug string, keys plainKeys) {
		artifact(name, id, slug, keys, keys)
		node("block", "PLAIN-1/"+slug+"#b1", keys)
		ends = append(ends, keys.end("a block of "+name, "block", "PLAIN-1/"+slug+"#b1"))
	}
	id := func(number int) string { return fmt.Sprintf("98000000-0000-4000-8000-%012d", number) }

	node("issue", "PLAIN-1", plain("PLAIN"))
	node("issue", "OTHER-1", plain("OTHER"))
	ends = append(ends, plain("PLAIN").end("an issue", "issue", "PLAIN-1"), plain("OTHER").end("an issue of another project", "issue", "OTHER-1"))
	document("a document", id(1), "plain", plain("PLAIN"))
	document("a document of another project", id(2), "other", plain("OTHER"))
	message("a message", id(11), plain("PLAIN"))
	ends = append(ends, plainEnd{name: "a document under the older name of its kind", kind: "document", id: "PLAIN-1/plain", item: "PLAIN", beside: "PLAIN"})
	artifact("a document without its node", id(4), "bare", plain("PLAIN"), plainKeys{withoutNode: true})

	message("1. a message with a second project", id(12), plainKeys{project: "PLAIN", seconds: []string{"OTHER"}, ownerRequired: false})
	message("1. a message whose second project is its own", id(13), plainKeys{project: "PLAIN", seconds: []string{"PLAIN"}, ownerRequired: false})
	message("1. a message whose source is not found", id(21), plainKeys{project: "PLAIN", seconds: []string{EveryProjectTarget}, ownerRequired: false})
	message("1. a message whose words can be anyone's", id(22), plainKeys{project: "PLAIN", seconds: []string{NobodyTarget}, ownerRequired: false})
	artifact("1. a document whose node has a second project", id(5), "second", plain("PLAIN"), plainKeys{project: "PLAIN", seconds: []string{"OTHER"}, ownerRequired: false})
	artifact("1. a document whose node is in another project", id(6), "moved", plain("PLAIN"), plain("OTHER"))
	document("2. a conversation's document", id(3), "owned", plainKeys{owner: "person:writer", parties: []string{"person:reader", "person:writer"}, seconds: none, ownerRequired: false})
	message("2. a message that needs an owner of its target", id(14), plainKeys{project: "PLAIN", seconds: none, ownerRequired: true})
	message("2. a message for its author alone", id(15), plainKeys{project: "PLAIN", seconds: none, ownerRequired: false, visibility: "author"})
	message(bareMessage, id(16), plainKeys{})
	message("3. a message whose second projects are unknown", id(17), plainKeys{project: "PLAIN"})
	message("3. a message without its node", id(18), plainKeys{project: "PLAIN", seconds: none, ownerRequired: false, withoutNode: true})
	message("3. a node without its message", id(19), plainKeys{project: "PLAIN", seconds: none, ownerRequired: false, withoutItem: true})
	message("3. a message that is gone", id(20), plainKeys{project: "PLAIN", seconds: none, ownerRequired: false, state: "gone"})
	artifact("3. a document whose node has no keys", id(7), "unfilled", plain("PLAIN"), plainKeys{})
	artifact("3. a document whose node is gone", id(8), "gone", plain("PLAIN"), plainKeys{project: "PLAIN", seconds: none, ownerRequired: false, state: "gone"})
	artifact(bareDocument, id(9), "keyless", plainKeys{}, plainKeys{withoutNode: true})
	ends = append(ends, plainEnd{name: "3. a document that does not exist", kind: "artifact", id: id(10)})
	ends = append(ends, plainEnd{name: "3. an issue that does not exist", kind: "issue", id: "NONE-1"})
	artifact("a renamed document", id(24), "renamed", plain("PLAIN"), plain("PLAIN"))
	node("artifact", "OTHER-1/before", plainKeys{project: "PLAIN", seconds: none, ownerRequired: false, state: "gone"})
	for name, named := range map[string]string{
		"3. a former address":                  "OTHER-1/before",
		"3. a former address without its node": "OTHER-1/earlier",
		"3. an empty name":                     "",
		"3. a slash that is no address":        "/",
		"3. an address with more behind it":    "OTHER-1/other/more",
		"3. an id with a slash behind it":      id(1) + "/plain",
		"3. a slug alone":                      "plain",
	} {
		ends = append(ends, plainEnd{name: name, kind: "artifact", id: named, nothing: true})
	}
	// Neither has a row behind its node that could give it a key.
	own := plainKeys{owner: "person:writer", parties: []string{"person:writer"}, seconds: none, ownerRequired: false}
	node("person", "writer", own)
	node("lens", id(31), own)
	ends = append(ends, plainEnd{name: "4. a person", kind: "person", id: "writer", item: "PLAIN"}, plainEnd{name: "4. a lens", kind: "lens", id: id(31), item: "PLAIN"})
	// The full way looks for a session under the lock of its first use, so no stamp that reads one may take the short way.
	for _, session := range []string{"plain-session", "plain-node-session"} {
		plant(t, database, "agent_sessions", map[string]any{"id": session, "project_key": "PLAIN", "target_project_keys": none})
	}
	node("session", "plain-node-session", plain("PLAIN"))
	ends = append(ends, plainEnd{name: "4. a session without a node", kind: "session", id: "plain-session"},
		plainEnd{name: "4. a session with a node", kind: "session", id: "plain-node-session", node: "PLAIN", workflow: "PLAIN"})
	return ends
}

// plainStampTable is how the comparison writes the rows of a table, one for each of plainLinks, and finds each again.
type plainStampTable struct {
	insert string
	// link is what plainLink.row gives for a row of the table.
	link string
	// sources are the ends that can stand on the source side.
	sources func(plainEnd) bool
	// from and to are what the rows give that the stamp reads for each side of a link. A row without a target has no to.
	from, to func(plainLink) []string
	// bare is a source end of which every row that the stamp reads is there without keys.
	bare string
}

const (
	bareMessage  = "3. a message without keys"
	bareDocument = "3. a document without keys or a node"
)

const (
	plainWho   = `'{"kind":"user","id":"writer"}'::jsonb`
	plainLinks = `unnest($1::text[], $2::text[], $3::text[], $4::text[]) as link(from_kind, from_id, to_kind, to_id)`
	plainTuple = `insert into %s (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select from_kind, from_id, 'mentions', to_kind, to_id, '2026-01-01'::timestamptz, ` + plainWho + `, 0 from ` + plainLinks
	plainEnds = `from_kind || ' ' || from_id || ' to ' || to_kind || ' ' || to_id`
)

func anyEnd(plainEnd) bool { return true }

func itemFrom(link plainLink) []string { return []string{link.from.item} }

func itemAndNodeTo(link plainLink) []string { return []string{link.to.item, link.to.beside} }

var plainStampTables = map[string]plainStampTable{
	"graph_tuples": {
		insert: plainTuple, link: plainEnds, sources: anyEnd,
		from: func(link plainLink) []string {
			if link.from.kind == "session" && link.to.kind != "value" {
				return []string{""}
			}
			return []string{link.from.node}
		},
		to: itemAndNodeTo, bare: bareMessage,
	},
	// The server writes only the nodes of a workflow as sources here. The stamp reads a workflow node of any kind alike, so
	// the ends stand in for them.
	"workflow_tuples": {
		insert: plainTuple, link: plainEnds, sources: anyEnd,
		from: func(link plainLink) []string { return []string{link.from.workflow} },
		to:   func(link plainLink) []string { return []string{link.to.item, link.to.beside, link.to.workflow} },
		bare: bareMessage,
	},
	"refs": {
		insert: `insert into %s (from_kind, from_id, to_kind, to_id, kind) select from_kind, from_id, to_kind, to_id, 'mentions' from ` + plainLinks,
		link:   plainEnds, sources: anyEnd,
		from: func(link plainLink) []string { return []string{link.from.item, link.from.beside} },
		to:   itemAndNodeTo, bare: bareMessage,
	},
	"block_refs": {
		insert: `insert into %s (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, 'b1', a.ref_key || '#b1', to_kind, to_id, 'mentions', 1 from ` + plainLinks + ` join public.artifacts a on a.ref_key = from_id`,
		link:    `'artifact ' || split_part(from_node, '#', 1) || ' to ' || to_kind || ' ' || to_id`,
		sources: func(end plainEnd) bool { return end.kind == "artifact" && strings.HasPrefix(end.id, "PLAIN-1/") },
		from:    itemFrom, to: itemAndNodeTo, bare: bareDocument,
	},
	"message_block_refs": {
		insert: `insert into %s (message_id, block_id, from_node, to_kind, to_id, kind)
			select from_id::uuid, 'b1', 'message/' || from_id || '#b1', to_kind, to_id, 'mentions' from ` + plainLinks,
		link:    `'message ' || message_id || ' to ' || to_kind || ' ' || to_id`,
		sources: func(end plainEnd) bool { return end.kind == "message" },
		from:    itemFrom, to: itemAndNodeTo, bare: bareMessage,
	},
	"graph_nodes": {
		insert: `insert into %s (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			select from_kind, from_id, 'x', 'project', 'live', '2026-01-01'::timestamptz, ` + plainWho + `, 0, 'PLAIN' from ` + plainLinks,
		link: `kind || ' ' || id || ' to  '`, sources: anyEnd,
		// The stamp also takes the project in an artifact's address, and an id names none.
		from: func(link plainLink) []string {
			if link.from.kind == "artifact" && !strings.Contains(link.from.id, "/") {
				return []string{""}
			}
			return append(itemFrom(link), "PLAIN")
		},
		bare: bareMessage,
	},
}

// plainStampCovered are the tables whose stamp the comparison leaves to another table of the same form.
var plainStampCovered = map[string]string{
	"ask_block_refs":     "message_block_refs",
	"comment_block_refs": "message_block_refs",
}

func TestEveryStampWithAShortWayIsCompared(t *testing.T) {
	t.Parallel()
	var short []string
	for name := range RowSecurityClasses {
		if RowSecurityClasses.hasPlainStamp(name) {
			short = append(short, name)
		}
	}
	for name := range plainStampTables {
		if !slices.Contains(short, name) {
			t.Errorf("the comparison covers %s, whose stamp has no short way", name)
		}
	}
	for _, name := range short {
		if _, compared := plainStampTables[name]; compared {
			continue
		}
		if _, compared := plainStampTables[plainStampCovered[name]]; !compared {
			t.Errorf("no comparison covers the short way of the stamp of %s", name)
		}
	}
}

// TestTheShortWayOfAStampGivesTheKeysOfItsFullWay writes every link between two ends (seedPlainEnds) under each form of
// the stamp. The short way decides who may read a row, so a row takes it exactly where no row that its stamp reads speaks
// against it. A row behind an end that neither way reads, such as the node of a message whose block cites, changes nothing.
func TestTheShortWayOfAStampGivesTheKeysOfItsFullWay(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ends := seedPlainEnds(t, database)
	for _, name := range slices.Sorted(maps.Keys(plainStampTables)) {
		t.Run(name, func(t *testing.T) { requireShortWay(t, database, name, ends) })
	}
}

// TestEveryAddressOfAnArtifactHasASlash holds the ground of eachSearch: a stamp takes a name without a slash for an id, so
// it would never find an artifact whose address has none.
func TestEveryAddressOfAnArtifactHasASlash(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PLAIN"})
	plant(t, database, "issues", map[string]any{"key": "PLAIN-1", "project_key": "PLAIN", "number": 1})
	plant(t, database, "agent_sessions", map[string]any{"id": "plain-session", "project_key": "PLAIN", "target_project_keys": []string{}})
	for _, form := range []struct {
		name, prepare string
		want          int
	}{
		{"as built", "select", 0},
		{"control: no trigger", "alter table artifacts disable trigger artifacts_ref_key", 3},
	} {
		t.Run(form.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := tx.Exec(ctx, form.prepare); err != nil {
				t.Fatal(err)
			}
			for _, write := range []string{
				`insert into artifacts (issue_key, project_key, session_id, slug, ref_key, name, kind, created_by)
					select issue_key, project_key, session_id, slug, 'stored-' || slug, 'a file', 'file', ` + plainWho + `
					from (values ('PLAIN-1', 'PLAIN', null, 'issue'), (null, 'PLAIN', null, 'project'), (null, null, 'plain-session', 'session')) owned(issue_key, project_key, session_id, slug)`,
				`update artifacts set ref_key = 'changed-' || slug`,
			} {
				if _, err := tx.Exec(ctx, write); err != nil {
					t.Fatal(err)
				}
				var stored, bare int
				if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where strpos(ref_key, '/') = 0 or ref_key is null) from artifacts`).Scan(&stored, &bare); err != nil {
					t.Fatal(err)
				}
				if stored != 3 || bare != form.want {
					t.Errorf("after %.6s: %d of %d addresses have no slash, want %d of 3", write, bare, stored, form.want)
				}
			}
		})
	}
}

// plainLink is one row between two ends.
type plainLink struct{ from, to plainEnd }

func (l plainLink) row() string {
	return l.from.kind + " " + l.from.id + " to " + l.to.kind + " " + l.to.id
}

// short is whether the short way gives the keys of the link in a table: the rows that its stamp reads for one side give
// one project, and those for the other side give one, the same or another.
func (l plainLink) short(table plainStampTable) bool {
	one := func(read []string) bool {
		return read[0] != "" && !slices.ContainsFunc(read, func(project string) bool { return project != read[0] })
	}
	return one(table.from(l)) && (table.to == nil || l.to.kind == "value" || one(table.to(l)))
}

func requireShortWay(t *testing.T, database *Store, name string, ends []plainEnd) {
	t.Helper()
	table := plainStampTables[name]
	columns := append(slices.Clone(RowSecurityClasses.KeyColumns(name)), "copied_project_keys", "copied_owner_required", "copied_parties")
	forms := plainStampForms(t, name)
	copies := map[string]string{}
	for form, function := range forms {
		held := "plain_" + form + "_" + name
		copies[form] = "public." + held
		changeRow(t, database, "create table public."+held+" (like public."+name+" including defaults)")
		changeRow(t, database, strings.Replace(function, "function public."+name+"_row_security_stamp()", "function public."+held+"_stamp()", 1))
		changeRow(t, database, "create trigger stamp before insert or update on public."+held+" for each row execute function public."+held+"_stamp()")
	}
	keys := func(form string) map[string]string {
		t.Helper()
		found, err := database.Pool.Query(t.Context(), "select "+table.link+", jsonb_build_array("+strings.Join(columns, ", ")+")::text from "+copies[form])
		if err != nil {
			t.Fatalf("read the keys of the %s form: %v", form, err)
		}
		held := map[string]string{}
		var row, value string
		if _, err := pgx.ForEachRow(found, []any{&row, &value}, func() error {
			held[row] = value
			return nil
		}); err != nil {
			t.Fatalf("read the keys of the %s form: %v", form, err)
		}
		return held
	}
	write := func(statement string, links ...plainLink) {
		t.Helper()
		sides := make([][]string, 4)
		for _, link := range links {
			for at, end := range []string{link.from.kind, link.from.id, link.to.kind, link.to.id} {
				sides[at] = append(sides[at], end)
			}
		}
		for form := range forms {
			changeRow(t, database, "truncate "+copies[form])
			changeRow(t, database, fmt.Sprintf(statement, copies[form]), sides[0], sides[1], sides[2], sides[3])
		}
	}
	short, wrong := 0, map[string]int{}
	judge := func(step string, wantShort func(plainLink) bool, links ...plainLink) {
		t.Helper()
		held := map[string]map[string]string{}
		for form := range forms {
			held[form] = keys(form)
			if len(held[form]) != len(links) {
				t.Fatalf("%sthe %s form holds %d rows, want %d", step, form, len(held[form]), len(links))
			}
		}
		for _, link := range links {
			what, row := step+link.from.name+" to "+link.to.name, link.row()
			full, found := held["full"][row]
			if !found {
				t.Fatalf("%s: no row", what)
			}
			if built := held["as_built"][row]; full != built {
				t.Errorf("%s: the stamp gives %s, and its full way alone %s", what, built, full)
			}
			if one := held["one_search"][row]; full != one {
				t.Errorf("%s: one search for an address and an id gives %s, and two give %s", what, one, full)
			}
			tookShort := !strings.Contains(held["marked"][row], plainStampMark)
			if want := wantShort(link); tookShort != want {
				t.Errorf("%s: takes the short way: %t, want %t", what, tookShort, want)
			}
			if tookShort {
				short++
			}
			for control := range plainControls {
				if held[control][row] != full {
					wrong[control]++
				}
			}
		}
	}
	targets := slices.Clone(ends)
	if name == "graph_tuples" {
		targets = append(targets, plainEnd{name: "a value", kind: "value", id: "live"})
	}
	if table.to == nil {
		targets = []plainEnd{{name: "nothing"}}
	}
	var links []plainLink
	for _, from := range ends {
		if !table.sources(from) {
			continue
		}
		for _, to := range targets {
			if from.linked(to) {
				links = append(links, plainLink{from, to})
			}
		}
	}
	write(table.insert, links...)
	requireLeftToFill(t, table, ends[0].name, links, keys("full"), keys("as_built"))

	changeRow(t, database, `insert into key_fills (table_name, started_at) values ($1, now())`, name)
	key := RowSecurityClasses[name].KeyColumn()
	for _, form := range []string{"full", "as_built"} {
		changeRow(t, database, "update "+copies[form]+" t set "+key+" = t."+key+" where "+RowSecurityClasses.unfilledRow(name, "t"))
	}
	full, built := keys("full"), keys("as_built")
	for _, link := range links {
		if row := link.row(); built[row] != full[row] {
			t.Errorf("after the fill: %s to %s: the link has %s, and by the full way alone %s", link.from.name, link.to.name, built[row], full[row])
		}
	}
	write(table.insert, links...)
	judge("", func(link plainLink) bool { return link.short(table) }, links...)
	if short == 0 {
		t.Error("no row takes the short way")
	}
	for control, lacks := range plainControls {
		if wrong[control] == 0 && (table.to != nil || control != "own_alone") {
			t.Errorf("control: without %s, the short way gives the same keys, so the comparison does not show it", lacks)
		}
	}
	if table.to == nil {
		return
	}

	// The second of two rows for one link finds the locks of the first held, in the statement that wrote both.
	write(table.insert, slices.Concat(links, links)...)
	var once int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from (
		select link from (
			select 'full' as form, `+table.link+` as link, jsonb_build_array(`+strings.Join(columns, ", ")+`) as keys from `+copies["full"]+`
			union all select 'as_built', `+table.link+`, jsonb_build_array(`+strings.Join(columns, ", ")+`) from `+copies["as_built"]+`
		) held group by link having count(*) filter (where form = 'full') <> 2 or count(*) filter (where form = 'as_built') <> 2 or count(distinct keys) <> 1
	) differ`).Scan(&once); err != nil {
		t.Fatalf("compare the rows of links that are named twice: %v", err)
	}
	if once != 0 {
		t.Errorf("%d links have other keys in one of the two rows that name them, or by one of the two ways", once)
	}

	never := func(plainLink) bool { return false }
	from := ends[slices.IndexFunc(ends, func(end plainEnd) bool { return table.sources(end) && end.item == "PLAIN" && end.node == "PLAIN" })]
	issue, other := plainLink{from, ends[0]}, plainLink{from, ends[1]}
	write(table.insert, issue)
	for _, step := range []struct {
		what, set string
		link      plainLink
	}{
		{"6. an update to an issue of another project: ", "to_id = 'OTHER-1'", other},
		{"6. an update back: ", "to_id = 'PLAIN-1'", issue},
		{"6. an update that changes no end: ", "to_id = to_id", issue},
		{"6. an update of a row without keys: ", "project_key = null, owner = null", issue},
	} {
		for form := range forms {
			changeRow(t, database, "update "+copies[form]+" set "+step.set)
		}
		judge(step.what, never, step.link)
	}
	write(strings.Replace(strings.Replace(table.insert, ", kind", ", copied_project_keys, kind", 1), "'mentions'", "'{OTHER}'::text[], 'mentions'", 1), issue)
	judge("5. a row that brings the second projects of its copy: ", never, issue)
}

// requireLeftToFill judges the rows that stamps wrote before the fill of their table began. A row has the keys of the full
// way or no key at all, and the links between a source without keys and a plain issue have to be without any.
func requireLeftToFill(t *testing.T, table plainStampTable, plain string, links []plainLink, full, built map[string]string) {
	t.Helper()
	bare := 0
	for _, link := range links {
		what, row := "before the fill: "+link.from.name+" to "+link.to.name, link.row()
		none := strings.Trim(built[row], "[]null, ") == ""
		if link.from.name == table.bare && (table.to == nil || link.to.name == plain) || link.from.name == plain && link.to.name == table.bare {
			bare++
			if !none {
				t.Errorf("%s: the stamp gives %s, want no key", what, built[row])
			}
		}
		if !none && built[row] != full[row] {
			t.Errorf("%s: the stamp gives %s, and its full way alone %s", what, built[row], full[row])
		}
	}
	if bare == 0 {
		t.Error("no link names a source without keys")
	}
}

// TestALinkAndTheFirstKeysOfItsSourceReachEachOther writes a link while its source gets its first keys. The source's keys
// come first, and the link waits for them. Or the link comes first: its stamp has found no keys and no begun fill, and
// before the link is stored the fill of its table begins. The fill and the source's keys then wait for the link. In the
// control, whose short way takes no lock, both pass it by, and it keeps no keys for good.
func TestALinkAndTheFirstKeysOfItsSourceReachEachOther(t *testing.T) {
	t.Parallel()
	const (
		document    = "98000000-0000-4000-8000-000000000001"
		noKeys      = `, target_project_keys = null, target_owner_required = null, target_parties = null`
		oldDocument = `update artifacts set subject_project = null where ref_key = 'ALPHA-1/spec'`
		oldIssue    = `update graph_nodes set subject_project = null` + noKeys + ` where kind = 'issue' and id = 'BETA-1'`
		oldBlock    = `update graph_nodes set subject_project = null` + noKeys + ` where kind = 'block' and id = 'ALPHA-1/spec#b1'`
		reference   = `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ('` + document + `', 'b1', 'ALPHA-1/spec#b1', 'issue', 'BETA-1', 'mentions', 1)`
		tuple = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('block', 'ALPHA-1/spec#b1', 'mentions', 'issue', 'BETA-1', now(), ` + plainWho + `, 0)`
	)
	firstKeys := func(old ...string) string {
		given := make([]string, len(old))
		for index, statement := range old {
			given[index] = strings.Replace(strings.Replace(statement, noKeys, "", 1), "subject_project = null", "subject_project = subject_project", 1)
		}
		return strings.Join(given, "; ")
	}
	for _, link := range []struct {
		name, table, insert string
		old                 []string
	}{
		{"a block of an old document", "block_refs", reference, []string{oldDocument}},
		{"a block of a new document that names an old issue", "block_refs", reference, []string{oldIssue}},
		// The link's stamp ends at the document, so nothing but the document's keys waits for it.
		{"a block of an old document that names an old issue", "block_refs", reference, []string{oldIssue, oldDocument}},
		{"a tuple of an old block", "graph_tuples", tuple, []string{oldBlock}},
	} {
		for _, form := range []struct {
			name   string
			locked bool
		}{{"as built", true}, {"control: no lock", false}} {
			// A tuple takes its seq, and with it a transaction id, before its stamp runs, so the fill waits for it even without
			// the lock.
			if link.table == "graph_tuples" && !form.locked {
				continue
			}
			open := func(t *testing.T) *Store {
				t.Helper()
				database := openTestStore(t)
				for _, project := range []string{"ALPHA", "BETA"} {
					plant(t, database, "projects", map[string]any{"key": project})
					plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project, "number": 1})
				}
				plant(t, database, "artifacts", map[string]any{"id": document, "kind": "doc", "issue_key": "ALPHA-1", "project_key": "ALPHA", "slug": "spec",
					"ref_key": "ALPHA-1/spec", "subject_project": "ALPHA"})
				for _, node := range [][3]string{{"issue", "BETA-1", "BETA"}, {"artifact", "ALPHA-1/spec", "ALPHA"}, {"block", "ALPHA-1/spec#b1", "ALPHA"}} {
					plant(t, database, "graph_nodes", map[string]any{"kind": node[0], "id": node[1], "state": "live", "visibility": "project",
						"subject_project": node[2], "target_project_keys": []string{}, "target_owner_required": false, "target_parties": []string{}})
				}
				graphCrossingStoreUnfilled(t, database, link.old...)
				stamp := plainStampForms(t, link.table)["as_built"]
				if !form.locked {
					end := strings.Index(stamp, plainStampEnd)
					unlocked := strings.ReplaceAll(stamp[:end], " for key share", "")
					if unlocked == stamp[:end] {
						t.Fatal("the short way takes no lock to remove")
					}
					stamp = unlocked + stamp[end:]
				}
				changeRow(t, database, stamp)
				return database
			}
			require := func(t *testing.T, database *Store, when, want string) {
				t.Helper()
				t.Log(when)
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+link.table+` t where to_id = 'BETA-1'`), want)
			}
			const complete, none = `{"project_key":"ALPHA","target_project_keys":["BETA"]}`, `{"project_key":null,"target_project_keys":null}`
			t.Run(link.name+"/"+form.name+"/its source's keys first", func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := open(t)
				source, sourcePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := source.Exec(ctx, firstKeys(link.old...)); err != nil {
					t.Fatal(err)
				}
				writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				answered := startRowSecurityStatement(t, ctx, writer, link.insert)
				err, early := awaitBlockedBy(t, database, sourcePID, writerPID, answered)
				// Without the lock the link can still wait at its foreign key, but its stamp has run by then.
				if early && form.locked {
					t.Fatalf("the link did not wait for its source's first keys: %v", err)
				}
				if committed := source.Commit(ctx); committed != nil {
					t.Fatal(committed)
				}
				if !early {
					err = testwait.Receive(t, "the link after its source has its keys", answered)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if form.locked {
					require(t, database, "before the fill", complete)
				} else {
					require(t, database, "before the fill", none)
				}
				startKeyFill(t, ctx, database, RowSecurityClasses, link.table).finish(t)
				require(t, database, "after the fill", complete)
			})
			t.Run(link.name+"/"+form.name+"/the link first", func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := open(t)
				changeRow(t, database, `create function hold_link() returns trigger language plpgsql as $$
					begin
						perform pg_advisory_xact_lock(96);
						return new;
					end $$;
					create trigger zzz_hold_link before insert on `+link.table+` for each row execute function hold_link()`)
				gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(96)`); err != nil {
					t.Fatal(err)
				}
				writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				stored := startRowSecurityStatement(t, ctx, writer, link.insert)
				if err, early := awaitBlockedBy(t, database, gatePID, writerPID, stored); early {
					t.Fatalf("the link was stored before its stamp could be held: %v", err)
				}
				fill := startKeyFill(t, ctx, database, RowSecurityClasses, link.table)
				if waits := fill.waits(t); waits != form.locked {
					t.Errorf("the fill of the link's table waits for the link: %t, want %t", waits, form.locked)
				}
				source, sourcePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				given := startRowSecurityStatement(t, ctx, source, firstKeys(link.old...))
				err, early := awaitBlockedBy(t, database, writerPID, sourcePID, given)
				if early == form.locked {
					t.Errorf("the source's first keys waited for the link: %t, want %t (%v)", !early, form.locked, err)
				}
				finish := func(what string, tx pgx.Tx, answered <-chan error) {
					t.Helper()
					if err := testwait.Receive(t, what, answered); err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit %s: %v", what, err)
					}
				}
				if early {
					if err != nil {
						t.Fatal(err)
					}
					if err := source.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if err := gate.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				finish("the link once its stamp is let go", writer, stored)
				if !early {
					finish("the source's first keys after the link", source, given)
				}
				fill.finish(t)
				if form.locked {
					require(t, database, "after both and the fill", complete)
				} else {
					require(t, database, "after both and the fill", none)
				}
			})
		}
	}
}

// TestASourceThatChangesBetweenItsLockAndItsReadGivesItsNewProject holds the change of a node's project open while a
// tuple of it is written. The tuple waits for the node's lock, and reads the node after it. In one statement both would
// wait as long and give the old project.
func TestASourceThatChangesBetweenItsLockAndItsReadGivesItsNewProject(t *testing.T) {
	t.Parallel()
	lockThenRead := regexp.MustCompile(`perform 1 from public\.graph_nodes p where ([^;]*?) order by [^;]*? for key share;\s+select ([^;]*?) into source_project, source_plain from public\.graph_nodes p where [^;]*;`)
	for _, form := range []struct {
		name  string
		stamp func(string) string
		waits bool
		want  string
	}{
		{"as built", strings.Clone, true, "BETA"},
		{"control: no lock", func(stamp string) string { return strings.ReplaceAll(stamp, "for key share", "") }, false, "ALPHA"},
		{"control: one statement", func(stamp string) string {
			return lockThenRead.ReplaceAllString(stamp, "select $2 into source_project, source_plain from public.graph_nodes p where $1 for key share;")
		}, true, "ALPHA"},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRacedChildren(t, database)
			node := map[string]any{"kind": "artifact", "id": "agent/writer/file", "state": "live", "visibility": "project", "subject_project": "ALPHA",
				"target_project_keys": []string{}, "target_owner_required": false, "target_parties": []string{}}
			plant(t, database, "graph_nodes", node)
			stamp, err := RowSecurityClasses.stampSQL("graph_tuples")
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, form.stamp(stamp))
			// The change keeps its own row for update until it ends, as the propagation of a changed node does.
			mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			for _, statement := range []string{
				`set local session_replication_role = replica`,
				`update graph_nodes set subject_project = 'BETA' where kind = 'artifact' and id = 'agent/writer/file'`,
				`select from graph_nodes where kind = 'artifact' and id = 'agent/writer/file' for update`,
			} {
				if _, err := mover.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			answered := startRowSecurityStatement(t, ctx, writer, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('artifact', 'agent/writer/file', 'state', 'value', 'live', now(), `+plainWho+`, 0)`)
			err, early := awaitBlockedBy(t, database, moverPID, writerPID, answered)
			if early == form.waits {
				t.Fatalf("the tuple waited for the change of its node: %t, want %t (%v)", !early, form.waits, err)
			}
			if committed := mover.Commit(ctx); committed != nil {
				t.Fatal(committed)
			}
			if !early {
				err = testwait.Receive(t, "the tuple after the node's change commits", answered)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where from_id = 'agent/writer/file'`),
				`{"project_key":"`+form.want+`","target_project_keys":[],"copied_project_keys":[]}`)
		})
	}
}

// TestTheLockFunctionTakesItsRowsInOneOrder reads the order in which the function takes its rows: it holds each row in
// turn, and sees which others the call has locked when it stops there. The unguarded form names each pair as often as
// the input does, and the guarded one once.
func TestTheLockFunctionTakesItsRowsInOneOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedPlainEnds(t, database)
	type lockedRow struct{ table, key string }
	var rows []lockedRow
	list := func(table, key, where string) {
		t.Helper()
		found, err := database.Pool.Query(ctx, `select `+key+` from public.`+table+` p where `+where)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(found, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range keys {
			rows = append(rows, lockedRow{table, value})
		}
	}
	// The call takes its ends from graph_nodes, so it never names an item without its node.
	list("artifacts", "id::text", "exists (select from public.graph_nodes n where n.kind = 'artifact' and n.id = p.ref_key)")
	list("messages", "id::text", "exists (select from public.graph_nodes n where n.kind = 'message' and n.id = p.id::text)")
	list("graph_nodes", "kind || ' ' || id", "kind in ('artifact', 'block', 'message', 'issue')")
	if len(rows) < 15 {
		t.Fatalf("the seed gives %d rows to lock, too few to show an order", len(rows))
	}
	key := func(table string) string {
		if table == "graph_nodes" {
			return "kind || ' ' || id"
		}
		return "id::text"
	}
	inputs := []RowSecurityLockInput{{Table: "graph_tuples", Rows: `select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(from_kinds, from_ids, kinds, to_kinds, to_ids) as input(from_kind, from_id, kind, to_kind, to_id)`}}
	orders := map[string][]lockedRow{}
	for _, form := range []struct {
		name    string
		guarded bool
	}{{"unguarded", false}, {"guarded", true}} {
		body, err := rowSecurityLockBody(RowSecurityClasses, slices.Clone(inputs), form.guarded)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `create or replace function public.plain_lock_`+form.name+`(from_kinds text[], from_ids text[], kinds text[], to_kinds text[], to_ids text[])
			returns void language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $lock$ `+body+` $lock$`)
		before := map[lockedRow]int{}
		for _, stop := range rows {
			locked := rowsLockedBefore(t, ctx, database, stop.table, key(stop.table), stop.key, form.name, func(tx pgx.Tx) []string {
				var free []string
				for _, table := range []string{"artifacts", "messages", "graph_nodes"} {
					found, err := tx.Query(ctx, `select `+key(table)+` from public.`+table+` for update skip locked`)
					if err != nil {
						t.Fatal(err)
					}
					keys, err := pgx.CollectRows(found, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					for _, value := range keys {
						free = append(free, table+" "+value)
					}
				}
				return free
			})
			before[stop] = 0
			for _, row := range rows {
				if row != stop && !slices.Contains(locked, row.table+" "+row.key) {
					before[stop]++
				}
			}
		}
		order := slices.Clone(rows)
		slices.SortStableFunc(order, func(a, b lockedRow) int { return before[a] - before[b] })
		for place, row := range order {
			if before[row] != place {
				t.Errorf("%s: the call holds %d rows when it stops at %s %s, want %d", form.name, before[row], row.table, row.key, place)
			}
		}
		orders[form.name] = order
	}
	if !slices.Equal(orders["guarded"], orders["unguarded"]) {
		t.Errorf("the guarded form takes its rows in the order %v, and the unguarded one %v", orders["guarded"], orders["unguarded"])
	}
}

// rowsLockedBefore calls the lock function while another transaction holds one row, and answers the rows that a third
// one can still take when the call waits there.
func rowsLockedBefore(t *testing.T, ctx context.Context, database *Store, table, key, stop, form string, free func(pgx.Tx) []string) []string {
	t.Helper()
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, `select from public.`+table+` where `+key+` = $1 for update`, stop); err != nil {
		t.Fatal(err)
	}
	caller, callerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	answered := startRowSecurityStatement(t, ctx, caller, `select public.plain_lock_`+form+`(array_agg('artifact'::text), array_agg(a.id), array_agg('mentions'::text), array_agg(b.kind), array_agg(b.id))
		from graph_nodes a cross join graph_nodes b cross join generate_series(1, 2) again
		where a.kind = 'artifact' and b.kind in ('artifact', 'block', 'message', 'issue')`)
	if err, early := awaitBlockedBy(t, database, holderPID, callerPID, answered); early {
		t.Fatalf("the call does not wait for %s %s: %v", table, stop, err)
	}
	reader, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	taken := free(reader)
	for _, tx := range []pgx.Tx{reader, holder} {
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := testwait.Receive(t, "the lock function after its row is free", answered); err != nil {
		t.Fatal(err)
	}
	if err := caller.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return taken
}
