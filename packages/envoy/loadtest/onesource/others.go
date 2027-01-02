package onesource

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	inOne = "one"

	ofDocuments = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where a.name <> '` + markedName + `' group by 1`
	ofOneIssue  = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where a.issue_key is not null and exists (select 1 from artifact_versions v where v.artifact_id = a.id) group by 1`
	ofVersions  = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where exists (select 1 from artifact_versions v where v.artifact_id = a.id) and a.name <> '` + markedName + `' group by 1`
	ofFollowed  = `select ask_id::text as id, '' as who, count(*) as rows from ask_followers group by 1`
	ofProjectOn = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where a.issue_key is null and a.project_key is not null and a.name <> '` + markedName + `' group by 1`
	ofBoards    = `select project_key as id, '' as who, count(*) as rows from issues group by 1`
	ofKnown     = `select project_key as id, '' as who, count(*) as rows from agent_sessions where project_key is not null group by 1`
	ofReplied   = `select c.id::text as id, '' as who, 1 + count(r.id) as rows from comments c left join comments r on r.reply_to = c.id group by 1`
	ofMessages  = `select m.id::text as id, '' as who, 1 + count(r.id) as rows from messages m left join messages r on r.in_reply_to = m.id group by 1`
	ofDeploys   = `select repo as id, '' as who, count(*) as rows from deploys group by 1`
	ofNothing   = `select '' as id, '' as who, 1::bigint as rows`

	newestVersion = `select max(number)::text from artifact_versions where artifact_id::text = $1`
	addressOf     = `select 'issues/' || issue_key || '/artifacts/' || slug from artifacts where id::text = $1`
	addressIn     = `select 'issues/' || a.issue_key || '/artifacts/' || a.slug || '/versions/' || (select max(number) from artifact_versions v where v.artifact_id = a.id) from artifacts a where a.id::text = $1`
	addressOn     = `select 'projects/' || project_key || '/artifacts/' || slug from artifacts where id::text = $1`
	someHandoffs  = `select coalesce(string_agg(id, ','), '') from (select id::text from handoffs where issue_key = $1 order by md5(id::text) limit 20) x`
	lastPhase     = `select phase from handoffs where issue_key = $1 order by created_at desc, id limit 1`
	someSessions  = `select coalesce(string_agg(id, ' '), '') from (select id from agent_sessions where project_key = $1 and id !~ '[[:space:]]' order by id limit 100) x`
	wordsOf       = `select coalesce((select string_agg(word, ' ') from (select word from regexp_split_to_table(title, '[^[:alnum:]]+') word where length(word) > 3 limit 2) x), 'load test') from issues where key = $1`
)

// Others are the requests of the load for which the check has no list: each route of reads that is
// judged by itself or makes a part of its family, in the form in which the load sends it. The program
// sends them alone, and only learns what one of them takes of the database.
func Others(reader string) []List {
	issues := fmt.Sprintf(ofIssues, "comments")
	on := func(before, after string, query ...string) func(Target, Times) Call {
		return func(t Target, _ Times) Call { return get(reader, before+t.ID+after, query...) }
	}
	address := func(after string) func(Target, Times) Call {
		return func(t Target, _ Times) Call { return get(reader, "/api/v1/"+t.word+after) }
	}
	plain := func(person, path string, query ...string) func(Target, Times) Call {
		return func(Target, Times) Call { return get(person, path, query...) }
	}
	own := func(path string, query ...string) func(Target, Times) Call {
		return func(t Target, _ Times) Call { return get(t.Who, path, query...) }
	}
	handoffs, results, messages := fmt.Sprintf(ofIssues, "handoffs"), fmt.Sprintf(ofIssues, "check_results"), fmt.Sprintf(ofIssues, "messages")
	searched := func(path string) func(Target, Times) Call {
		return func(t Target, _ Times) Call { return get(reader, path, "q", t.word) }
	}
	lists := []List{
		{Name: "the questions that point at a document", Ranked: ofDocuments, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v1/references/questions", "kind", "artifact", "id", t.ID)
		}},
		{Name: "the questions that point at a question", Ranked: ofFollowed, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v1/references/questions", "kind", "ask", "id", t.ID)
		}},
		{Name: "an issue", Ranked: issues, Request: on("/api/v1/issues/", "")},
		{Name: "what points at an issue", Ranked: issues, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v1/references", "to", "dispatch://"+t.ID)
		}},
		{Name: "the references of an issue", Ranked: issues, Request: on("/api/v1/issues/", "/references", "counts", "only", "versions", "latest")},
		{Name: "the events of an issue", Ranked: issues, Request: on("/api/v1/issues/", "/events", "after", "0", "limit", "200")},
		{Name: "a search", Ranked: issues, Word: wordsOf, Request: searched("/api/v1/search")},
		{Name: "the results of a search", Ranked: issues, Word: wordsOf, Request: searched("/api/v1/search/results")},
		{Name: "a question", Ranked: ofFollowed, Request: on("/api/v1/asks/", "")},
		{Name: "the replies to a person", Ranked: ofPeople, Request: func(t Target, _ Times) Call { return get(t.Who, "/api/v1/me/replies") }},
		{Name: "a version of a document", Ranked: ofVersions, Word: newestVersion, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v1/artifacts/"+url.PathEscape(t.ID)+"/versions/"+t.word)
		}},
		{Name: "a version of an issue's document", Ranked: ofOneIssue, Word: addressIn, Request: address("")},
		{Name: "the text of a document", Ranked: ofVersions, Request: on("/api/v1/artifacts/", "/text")},
		{Name: "the text of an issue's document", Ranked: ofOneIssue, Word: addressOf, Request: address("/text")},
		{Name: "the documents of an issue", Ranked: issues, Request: on("/api/v1/issues/", "/artifacts")},
		{Name: "an issue's document", Ranked: ofOneIssue, Word: addressOf, Request: address("")},
		{Name: "a document", Ranked: ofDocuments, Request: on("/api/v1/artifacts/", "")},
		{Name: "the blocks of a document", Ranked: ofVersions, Request: on("/api/v1/artifacts/", "/blocks")},
		{Name: "the blocks of an issue's document", Ranked: ofOneIssue, Word: addressOf, Request: address("/blocks")},
		{Name: "the reviews of a document", Ranked: ofVersions, Request: on("/api/v1/artifacts/", "/reviews")},
		{Name: "a project's document", Ranked: ofProjectOn, Word: addressOn, Request: address("")},
		{Name: "the documents of a project", Ranked: ofBoards, Request: on("/api/v1/projects/", "/artifacts")},
		{Name: "a comment", Ranked: ofReplied, Request: on("/api/v1/comments/", "")},
		{Name: "how many questions wait for a person", Ranked: ofPeople, Request: func(t Target, times Times) Call {
			call := own("/api/v1/me/asks/waiting-count")(t, times)
			call.Renamed = "/api/v2/me/asks/waiting-count"
			return call
		}},
		{Name: "the events of an issue, by page", Ranked: issues, Request: on("/api/v2/issues/", "/events")},
		{Name: "the events, by page", Ranked: ofNothing, Request: plain("", "/api/v2/events")},
		{Name: "the log of the events", Ranked: ofNothing, Request: plain("", "/api/v1/events/log")},
		{Name: "an issue, in its second form", Ranked: issues, Request: on("/api/v2/issues/", "")},
		{Name: "what points at an issue, by page", Ranked: issues, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v2/references", "to", "dispatch://"+t.ID)
		}},
		{Name: "the login of a token", Ranked: ofNothing, Request: plain("", "/api/v1/whoami")},
		{Name: "the list of the routes", Ranked: ofNothing, Request: plain("", "/api/v1")},
		{Name: "the handoffs of an issue", Ranked: handoffs, Request: on("/api/v1/issues/", "/handoffs")},
		{Name: "the texts of an issue's handoffs", Ranked: handoffs, Word: someHandoffs, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v1/issues/"+t.ID+"/handoffs/bodies", "ids", t.word)
		}},
		{Name: "the last handoff of a phase", Ranked: handoffs, Word: lastPhase, Request: func(t Target, _ Times) Call {
			return get(reader, "/api/v1/issues/"+t.ID+"/handoffs/"+url.PathEscape(t.word)+"/latest")
		}},
		{Name: "the coverage of an issue", Ranked: results, Request: on("/api/v1/issues/", "/coverage")},
		{Name: "the results of an issue", Ranked: results, Request: on("/api/v1/issues/", "/results", "results", "standing", "comparisons", "none")},
		{Name: "the summary of an issue", Ranked: issues, Request: on("/api/v1/issues/", "/summary")},
		{Name: "the messages of an issue", Ranked: messages, Request: on("/api/v1/issues/", "/messages")},
		{Name: "who holds the roles of an issue", Ranked: issues, Request: on("/api/v1/issues/", "/role-holders")},
		{Name: "a message", Ranked: ofMessages, Request: on("/api/v1/messages/", "")},
		{Name: "the sessions", Ranked: ofNothing, Request: plain("", "/api/v1/agents")},
		{Name: "the sessions, by page", Ranked: ofNothing, Request: plain("", "/api/v2/agents")},
		{Name: "the states of a hundred sessions", Ranked: ofKnown, Word: someSessions, Request: func(t Target, _ Times) Call {
			return Call{Method: http.MethodGet, Person: reader, Path: "/api/v1/agents/states?" + url.Values{"id": strings.Fields(t.word)}.Encode()}
		}},
		{Name: "the board of a project", Ranked: ofBoards, Request: func(t Target, _ Times) Call { return get(reader, "/api/v1/issues", "project", t.ID) }},
		{Name: "the board of a project, by page", Ranked: ofBoards, Request: on("/api/v2/projects/", "/issues")},
		{Name: "who belongs to a project", Ranked: ofBoards, Request: on("/api/v1/projects/", "/membership")},
		{Name: "the priorities", Tell: tellPriorities, Ranked: ofNothing, Request: plain(reader, "/api/v2/priorities")},
		{Name: "the reviews that wait for a person", Ranked: ofPeople, Request: own("/api/v1/me/reviews")},
		{Name: "the requests for a credential", Ranked: ofPeople, Request: own("/api/v1/credential-requests", "approver", "me")},
		{Name: "the deploys of a repository", Ranked: ofDeploys, Request: func(t Target, _ Times) Call { return get(reader, "/api/v1/deploys", "repo", t.ID) }},
	}
	for i := range lists {
		lists[i].Rows = inOne
	}
	return lists
}

func worded(ctx context.Context, db *pgx.Conn, asked []Asked) error {
	for i, one := range asked {
		if one.List.Word == "" {
			continue
		}
		words, err := column(ctx, db, one.List.Word, one.Target.ID)
		if err != nil {
			return Fail("the words for "+one.List.Name, err)
		}
		if len(words) != 1 {
			return Refuse("nobody finds the words for " + one.List.Name)
		}
		asked[i].Target.word = words[0]
	}
	return nil
}
