//go:build testhooks

package store

import (
	"cmp"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const (
	graceWrites         = `{"kind":"user","id":"grace"}`
	erinWrites          = `{"kind":"user","id":"erin"}`
	unplacedAgentWrites = `{"kind":"session","id":"direct-unplaced"}`
	privateAgentWrites  = `{"kind":"session","id":"direct-private"}`

	nextVersion = `insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, (select count(*) + 1 from artifact_versions held where held.artifact_id = a.id), 'words', jsonb_build_array($2::jsonb) from artifacts a where a.id = $1::uuid`
	commentOnFile = `insert into comments (artifact_id, author, body) values ($1::uuid, $2, 'Words.') returning id::text`
	fileSaid      = `insert into events (artifact_id, type, actor, payload, notify, seq)
		select artifact_id, 'comment.created', author, jsonb_build_object('id', id, 'body', body), false, (select count(*) + 1 from events) from comments where id = $1::uuid`
	eventOfFile = "payload ->> 'id' = $1::text"
)

// fileReaders are the readers of a file, of a comment on it and of the rows below that comment. erin writes most comments. Each
// full member reads what is in no project, and a limited person only what names them among its parties.
var fileReaders = map[string]Viewer{
	"erin, who wrote the comment":            {Person: "erin", Open: true, Sees: publicProjectAlone},
	"carol, who made a file":                 {Person: "carol", Open: true, Sees: publicProjectAlone},
	"a member who sees every project":        {Person: "dave", Open: true, Sees: everyDirectProject},
	"frank, the limited person of an agent":  {Person: "frank", Sees: publicProjectAlone},
	"grace, a limited person without agents": {Person: "grace", Sees: publicProjectAlone},
	"the agent of the private project":       {Session: agentOfPrivate, HeldTo: directPrivate, Sees: []string{directPrivate}},
	"an agent of the public project":         {Session: agentOfPublic, HeldTo: directPublic, Sees: publicProjectAlone},
	"frank's agent without a project":        {Session: agentUnplaced, Person: "frank", Sees: publicProjectAlone},
}

// storeFile writes a file and its first version, as a request of the viewer where one is given: only then do the keys of what
// an agent writes name the agent's person.
func storeFile(t *testing.T, database *Store, viewer *Viewer, column, place, author string) (id string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if viewer != nil {
			if err := SetViewer(t.Context(), tx, *viewer); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(t.Context(), `insert into artifacts (`+column+`, slug, name, kind, created_by) values ($1, 'notes-' || gen_random_uuid(), 'Notes', 'doc', $2) returning id::text`, place, author).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), nextVersion, id, author)
		return err
	}); err != nil {
		t.Fatalf("store a file of %s: %v", place, err)
	}
	return id
}

func storeCommentOnFile(t *testing.T, database *Store, file, author, project string) (comment string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), commentOnFile, file, author).Scan(&comment); err != nil {
		t.Fatalf("store a comment on the file %s: %v", file, err)
	}
	changeRow(t, database, fileSaid, comment)
	for _, name := range slices.Sorted(maps.Keys(belowAComment)) {
		plantBelowAComment(t, database, name, comment, project)
	}
	return comment
}

// TestACommentOnAFileIsForTheReadersOfTheFile: a comment on a file takes the keys of the file's own row, also where the file
// belongs to a conversation with an agent and stands in no project. Its writer is not among its readers by that alone, and
// loses it with the file. So it is for each row below the comment. What was copied from the comment before the file went
// elsewhere keeps the readers of that day.
func TestACommentOnAFileIsForTheReadersOfTheFile(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `update agent_sessions set person = 'frank' where id = $1`, agentUnplaced)
	unplacedAgent := fileReaders["frank's agent without a project"]
	everyMember := []string{"erin, who wrote the comment", "carol, who made a file", "a member who sees every project"}
	ofPrivate := []string{"a member who sees every project", "the agent of the private project"}
	for _, file := range []struct {
		name                           string
		writes                         *Viewer
		column, place, author, project string
		writer                         string
		readers                        []string
		moves                          string
		after                          []string
	}{
		{name: "a file of an agent without a project", writes: &unplacedAgent, column: "session_id", place: agentUnplaced, author: unplacedAgentWrites, readers: append([]string{"frank, the limited person of an agent", "frank's agent without a project"}, everyMember...)},
		{name: "a file that a person gave such an agent", column: "session_id", place: agentUnplaced, author: carolWrites, readers: everyMember},
		{name: "a file that a limited person gave such an agent", column: "session_id", place: agentUnplaced, author: graceWrites, writer: graceWrites,
			readers: append([]string{"grace, a limited person without agents"}, everyMember...)},
		{name: "a file without a project on which a limited person wrote", column: "session_id", place: agentUnplaced, author: carolWrites, writer: graceWrites, readers: everyMember},
		{name: "a file of an agent's own project", column: "session_id", place: agentOfPrivate, author: privateAgentWrites, readers: ofPrivate},
		{name: "a document of a project", column: "project_key", place: directPrivate, author: carolWrites, project: directPrivate, readers: ofPrivate},
		{name: "a file that whoever wrote the comment lost", column: "session_id", place: agentUnplaced, author: carolWrites, readers: everyMember,
			moves: `{"kind":"user","id":"dave","project":"DIRPRIV"}`, after: ofPrivate},
	} {
		t.Run(file.name, func(t *testing.T) {
			id := storeFile(t, database, file.writes, file.column, file.place, file.author)
			comment := storeCommentOnFile(t, database, id, cmp.Or(file.writer, erinWrites), file.project)
			require := func(when string, readers, ofCopies []string) {
				t.Helper()
				if held, want := keysHeldIn(t, database, "comments", "id = $1", comment), fileKeys(t, database, id); held != want {
					t.Errorf("%s the comment holds %s, and its file %s", when, held, want)
				}
				rows := map[string]struct{ where, id string }{"artifacts": {"id = $1::uuid", id}, "comments": {"id = $1::uuid", comment}, "events": {eventOfFile, comment}}
				for table, row := range belowAComment {
					rows[table] = struct{ where, id string }{row.where, comment}
				}
				for _, table := range slices.Sorted(maps.Keys(rows)) {
					want := readers
					if slices.Contains([]string{"comment_deliveries", "delivery_intents", "events", "post_body_history"}, table) {
						want = ofCopies
					}
					for _, name := range slices.Sorted(maps.Keys(fileReaders)) {
						if reads := readsRow(t, request, fileReaders[name], table, rows[table].where, rows[table].id); reads != slices.Contains(want, name) {
							t.Errorf("%s %s reads the row of %s: %t, want %t", when, name, table, reads, !reads)
						}
					}
				}
			}
			require("as written", file.readers, file.readers)
			if file.moves != "" {
				changeRow(t, database, nextVersion, id, file.moves)
				require("after the file's next version", file.after, file.readers)
			}
		})
	}
	requireRowSecurityExpectedKeys(t, database, []string{"artifacts", "comments", "events"})
}

// fileKeys are the file's keys in the form of keysHeldIn. A file names no second project.
func fileKeys(t *testing.T, database *Store, file string) (keys string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object('project', subject_project, 'owner', owner, 'parties', parties, 'targets', '{}'::text[],
		'target owner', false, 'target parties', '{}'::text[])::text from artifacts where id = $1`, file).Scan(&keys); err != nil {
		t.Fatalf("read the keys of the file %s: %v", file, err)
	}
	return keys
}

// TestACommentOnAFileFromBeforeTheKeyFillGetsTheKeysOfTheFile: before the key fill has begun, a file of an agent without a
// project has no keys, and a comment on it waits with it. The check that a later release puts on comments refuses such a
// comment then, and takes it once the key fill has ended.
func TestACommentOnAFileFromBeforeTheKeyFillGetsTheKeysOfTheFile(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('DIRPUB', 'direct public', 'alice')`)
	changeRow(t, database, `insert into agent_sessions (id, person) values ($1, 'bob')`, agentUnplaced)
	file := storeFile(t, database, nil, "session_id", agentUnplaced, carolWrites)
	comment := storeCommentOnFile(t, database, file, erinWrites, "")
	_, complete, found := RowSecurityKeyCheck(RowSecurityClasses, "comments")
	if !found {
		t.Fatal("no check of the keys of comments is there")
	}
	const putCheck = `alter table comments add constraint later_key_check check (`
	if _, err := database.Pool.Exec(t.Context(), putCheck+complete+`)`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("before the key fill the check answers %v, want the comment refused, or there is nothing to fill", err)
	}

	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	held, want := keysHeldIn(t, database, "comments", "id = $1", comment), fileKeys(t, database, file)
	if held != want || countRowSecurityRows(t, database, "artifacts", "t.owner = 'person:carol'") != 1 {
		t.Errorf("after the key fill the comment holds %s, and its file %s, want the keys of a file that carol made", held, want)
	}
	if _, err := database.Pool.Exec(t.Context(), putCheck+complete+`)`); err != nil {
		t.Errorf("after the key fill the check refuses the comment: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(belowAComment)) {
		if waiting := countRowSecurityRows(t, database, name, RowSecurityClasses.unfilledRow(name, "t")); waiting != 0 {
			t.Errorf("after the key fill %d rows of %s below the comment have no keys", waiting, name)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"artifacts", "comments", "events"})
}
