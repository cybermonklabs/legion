package main

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyConversation is one session's conversation, which no issue and no project holds: a message to
// the session, a file of the conversation, and an ask and a comment on the file, all by one person.
// Each word stands in its own text alone.
type copyConversation struct {
	session, project, author             string
	message, name, content, ask, comment string
}

func (c copyConversation) words() []string {
	return []string{c.author, c.message, c.name, c.content, c.ask, c.comment}
}

// TestTheScrubReplacesAConversationThatProductionHides writes the same conversation with two
// sessions: one that worked in the private project SHUT and one that worked in the public project
// OPEN alone. The server writes the message and the file; the ask and the comment are stored as rows
// with their nodes, since no route makes either on a conversation's file. Production's own clauses,
// read for a full member who is no party to either, hide every row of the first and show every row
// of the second. So after the scrub no table holds a word of the first, and the second keeps each of
// its words. The first author's node of the graph, which everybody sees and which alone would keep
// the login readable, is deleted before.
func TestTheScrubReplacesAConversationThatProductionHides(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	hidden := copyConversation{
		session: "ses-tidewrack", project: "SHUT", author: "wrenfold",
		message: "brindlemoor", name: "cawdreyfen", content: "dunsterhithe", ask: "elvermarsh", comment: "farrowgill",
	}
	shown := copyConversation{
		session: "ses-larchwood", project: "OPEN", author: "quillon",
		message: "gorsebeck", name: "hollinfirth", content: "inglethwaite", ask: "jarrowmere", comment: "kelderscar",
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	writeSmallCopySource(t, database, "OPEN", 1)
	writeSmallCopySource(t, database, "SHUT", 1)
	files := map[string]string{}
	t.Run("write the conversations", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for _, c := range []copyConversation{hidden, shown} {
			post := func(path, contentType string, body io.Reader) []byte {
				t.Helper()
				request := httptest.NewRequest(http.MethodPost, path, body)
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("X-Dispatch-User", c.author+"@example.com")
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				if answer.Code != http.StatusCreated {
					t.Fatalf("POST %s -> %d: %s", path, answer.Code, answer.Body)
				}
				return answer.Body.Bytes()
			}
			post("/api/v1/agents/"+c.session+"/messages", "application/json", strings.NewReader(`{"body":"Look at the `+c.message+` first.","delivery":"steer"}`))
			form, formType, err := apitest.MultipartUpload(map[string]string{"name": c.name + ".txt"}, c.name+".txt", "text/plain", []byte("The "+c.content+" stands.\n"))
			if err != nil {
				t.Fatal(err)
			}
			var uploaded struct {
				Artifact model.Artifact `json:"artifact"`
			}
			if err := json.Unmarshal(post("/api/v1/agents/"+c.session+"/artifacts", formType, form), &uploaded); err != nil {
				t.Fatal(err)
			}
			files[c.session] = uploaded.Artifact.ID
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	for _, c := range []copyConversation{hidden, shown} {
		login := c.author + "@example.com"
		exec(`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, c.session, c.project)
		exec(`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`, c.session, login)
		author, parties := model.Actor{Kind: "user", ID: login}, []string{graphstore.PartySession(c.session)}
		var ask, comment string
		if err := database.Pool.QueryRow(ctx, `insert into asks (artifact_id, author, question) values ($1, $2, $3) returning id::text`,
			files[c.session], author, "Is the "+c.ask+" right?").Scan(&ask); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(ctx, `insert into comments (artifact_id, author, body) values ($1, $2, $3) returning id::text`,
			files[c.session], author, "The "+c.comment+" is not.").Scan(&comment); err != nil {
			t.Fatal(err)
		}
		commentNode, _ := graphstore.CommentFacts(nil, comment, author, time.Now(), graphstore.NoEvent, "", "", "", parties)
		for _, node := range []graphstore.Node{graphstore.AskNode(ask, "", parties, author, time.Now()), commentNode} {
			exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				node.Kind, node.ID, node.Supertag, node.Visibility, node.State, node.MadeAt, node.MadeBy, node.SourceEvent, node.Parties)
		}
	}
	exec(`insert into session_projects_filled default values on conflict do nothing`)
	exec(`update projects set visibility = 'private' where key = 'SHUT'`)
	exec(`insert into people (email, member_kind) values ('reader@example.com', 'full')`)
	exec(`delete from graph_tuples where from_kind = 'person' and from_id = $1`, hidden.author+"@example.com")
	exec(`delete from graph_nodes where kind = 'person' and id = $1`, hidden.author+"@example.com")

	reader, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: "reader@example.com", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatal(err)
	}
	if !reader.Open || !reader.AnyPrivate {
		t.Fatalf("the reader is %+v, want an open viewer of a deployment that holds a private project", reader)
	}
	for _, c := range []struct {
		copyConversation
		seen bool
	}{{hidden, false}, {shown, true}} {
		rows, err := database.Pool.Query(ctx, `
			select 'node of the ' || n.kind, `+access.PartyClause("n.parties", "$1")+` from graph_nodes n where 'session:' || $2::text = any(n.parties)
			union all
			select 'message', `+access.MessageClause("m", "$1")+` from messages m where m.target = 'session:' || $2::text
			union all
			select 'file', `+access.DocumentClause("a", "$1")+` from artifacts a where a.session_id = $2::text
			union all
			select 'ask', `+access.ItemOwnerClause("k.issue_key", "k.artifact_id", "$1")+` from asks k join artifacts a on a.id = k.artifact_id where a.session_id = $2::text
			union all
			select 'comment', `+access.ItemOwnerClause("k.issue_key", "k.artifact_id", "$1")+` from comments k join artifacts a on a.id = k.artifact_id where a.session_id = $2::text`,
			access.VisibilityArgument(reader), c.session)
		if err != nil {
			t.Fatal(err)
		}
		var read []string
		var what string
		var seen bool
		if _, err := pgx.ForEachRow(rows, []any{&what, &seen}, func() error {
			read = append(read, what)
			if seen != c.seen {
				t.Errorf("production shows the reader the %s of %s's conversation: %t, want %t", what, c.session, seen, c.seen)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"node of the message", "node of the artifact", "node of the ask", "node of the comment", "message", "file", "ask", "comment"} {
			if !slices.Contains(read, want) {
				t.Errorf("%s's conversation holds no %s: the server wrote %v", c.session, want, read)
			}
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	if _, _, err := scrubPrivateData(ctx, database, nil, 11, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	held := map[string][]string{}
	table := ""
	for line := range strings.SplitSeq(strings.ToLower(dumpDataAsCopy(t, ctx, database)), "\n") {
		if name, ok := strings.CutPrefix(line, "copy "); ok && strings.HasSuffix(name, " from stdin;") {
			table = strings.TrimSuffix(name, " from stdin;")
			continue
		}
		for _, word := range slices.Concat(hidden.words(), shown.words()) {
			if (strings.Contains(line, word) || strings.Contains(line, hex.EncodeToString([]byte(word)))) && !slices.Contains(held[word], table) {
				held[word] = append(held[word], table)
			}
		}
	}
	for _, word := range hidden.words() {
		if len(held[word]) > 0 {
			t.Errorf("the copy holds %s, a word of the conversation production hides, in %v", word, held[word])
		}
	}
	for _, word := range shown.words() {
		if len(held[word]) == 0 {
			t.Errorf("the copy holds %s, a word of the conversation production shows, in no table", word)
		}
	}
}
