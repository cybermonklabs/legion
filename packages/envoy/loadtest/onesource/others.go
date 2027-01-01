package onesource

import (
	"context"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5"
)

const (
	inOne = "one"

	ofDocuments = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where a.name <> '` + markedName + `' group by 1`
	ofOneIssue  = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where a.issue_key is not null and exists (select 1 from artifact_versions v where v.artifact_id = a.id) group by 1`
	ofVersions  = `select a.id::text as id, '' as who, count(*) as rows from comments x join artifacts a on a.id = x.artifact_id where exists (select 1 from artifact_versions v where v.artifact_id = a.id) and a.name <> '` + markedName + `' group by 1`
	ofFollowed  = `select ask_id::text as id, '' as who, count(*) as rows from ask_followers group by 1`

	newestVersion = `select max(number)::text from artifact_versions where artifact_id::text = $1`
	addressOf     = `select 'issues/' || issue_key || '/artifacts/' || slug from artifacts where id::text = $1`
	addressIn     = `select 'issues/' || a.issue_key || '/artifacts/' || a.slug || '/versions/' || (select max(number) from artifact_versions v where v.artifact_id = a.id) from artifacts a where a.id::text = $1`
	wordsOf       = `select coalesce((select string_agg(word, ' ') from (select word from regexp_split_to_table(title, '[^[:alnum:]]+') word where length(word) > 3 limit 2) x), 'load test') from issues where key = $1`
)

// Others are the requests of the load for which the check has no list: each route that makes a large
// part of its family, in the form in which the load sends it. The program sends them alone, and only
// learns what one of them takes of the database.
func Others(reader string) []List {
	issues := fmt.Sprintf(ofIssues, "comments")
	on := func(before, after string, query ...string) func(Target, Times) Call {
		return func(t Target, _ Times) Call { return get(reader, before+t.ID+after, query...) }
	}
	address := func(after string) func(Target, Times) Call {
		return func(t Target, _ Times) Call { return get(reader, "/api/v1/"+t.word+after) }
	}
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
	}
	for i := range lists {
		lists[i].Rows = inOne
	}
	return lists
}

// worded gives each item the words that its request needs and that no log and no record may hold.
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
