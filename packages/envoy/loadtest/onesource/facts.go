package onesource

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	aComment     Word = "comment"
	aQuestion    Word = "question"
	aQueuedRun   Word = "queued run"
	aShortAnswer Word = "short answer"
)

var nodeOf = map[Word]string{aComment: "comment", aQuestion: "ask", aQueuedRun: "interaction", aShortAnswer: "interaction"}

type told struct {
	toKind, to, at string
	holds          bool
}

type graphItem struct {
	state, project, made string
	by, attributes       map[string]any
	facts                map[string][]told
}

const utcText = `to_char(%s at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`

func utc(column string) string { return strings.Replace(utcText, "%s", column, 1) }

func fromGraph(ctx context.Context, db *pgx.Conn, kind string, ids []string) (map[string]*graphItem, error) {
	items := map[string]*graphItem{}
	rows, err := db.Query(ctx, `select id, state, coalesce(project_key, ''), `+utc("made_at")+`, made_by, attributes from public.graph_nodes where kind = $1 and id = any($2)`, kind, ids)
	if err != nil {
		return nil, Fail("the nodes of the graph", err)
	}
	for rows.Next() {
		var id string
		var by, attributes []byte
		item := &graphItem{facts: map[string][]told{}}
		if err := rows.Scan(&id, &item.state, &item.project, &item.made, &by, &attributes); err != nil {
			return nil, Fail("the nodes of the graph", err)
		}
		item.by, item.attributes = object(by), object(attributes)
		items[id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, Fail("the nodes of the graph", err)
	}
	rows, err = db.Query(ctx, `select from_id, kind, to_kind, to_id, `+utc("at")+`, asserted from public.graph_tuples where from_kind = $1 and from_id = any($2) order by seq`, kind, ids)
	if err != nil {
		return nil, Fail("the facts of the graph", err)
	}
	for rows.Next() {
		var id, fact string
		var one told
		if err := rows.Scan(&id, &fact, &one.toKind, &one.to, &one.at, &one.holds); err != nil {
			return nil, Fail("the facts of the graph", err)
		}
		if item := items[id]; item != nil {
			item.facts[fact] = append(item.facts[fact], one)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, Fail("the facts of the graph", err)
	}
	return items, nil
}

func object(raw []byte) map[string]any {
	value, _ := decoded(raw)
	held, _ := value.(map[string]any)
	return held
}

func (g *graphItem) stands(kind Word) bool {
	if g == nil || g.state == "gone" {
		return false
	}
	return nodeOf[kind] != "interaction" || g.attributes["source"] == tableOf[kind]
}

func (g *graphItem) newest(fact string) (string, bool) {
	for _, one := range slices.Backward(g.facts[fact]) {
		if one.toKind == "value" {
			return one.to, one.holds
		}
	}
	return "", false
}

func (g *graphItem) present(fact, toKind string) []told {
	last := map[string]told{}
	for _, one := range g.facts[fact] {
		if one.toKind == toKind {
			last[one.toKind+" "+one.to] = one
		}
	}
	var held []told
	for _, one := range last {
		if one.holds {
			held = append(held, one)
		}
	}
	slices.SortFunc(held, func(a, b told) int { return strings.Compare(a.to, b.to) })
	return held
}

type facts map[string]string

const (
	factAuthor, factMade, factDocument, factAnchor, factBlock = "author", "created_at", "document", "anchor", "block"
	factState, factResolution, factFollowers                  = "state", "resolution", "followers"
	factSelected, factText, factAnswered, factAnswerer        = "answer.selected", "answer.text", "answer.at", "answer.user"
	factAct                                                   = "answer.act"
	factConversation, factParts                               = "conversation", "parts"
	factNode                                                  = "node"
)

var factNames = []string{
	factAuthor, factMade, factDocument, factAnchor, factBlock, factState, factResolution, factFollowers, "answer", "selected", "text", "at", "user", "act",
	factConversation, factParts, factNode, factProject, factFollower, factWords, factEnds, factCard, factPart, factPartMade,
}

var comparedFacts = []string{
	factAuthor, factMade, factDocument, factAnchor, factBlock, factState, factResolution, factFollowers, factSelected, factText, factAnswered, factAnswerer, factAct,
	factConversation, factParts, factProject, factFollower, factWords, factEnds, factCard, factPart, factPartMade,
}

const nothing = "null"

func (g *graphItem) stated(kind Word) facts {
	documents := func(fact, toKind string) string {
		var ids []string
		for _, one := range g.present(fact, toKind) {
			ids = append(ids, one.to)
		}
		return listed(ids)
	}
	out := facts{factMade: timeText(g.made)}
	switch kind {
	case aComment:
		out[factAuthor] = canonical(person(g.by))
		out[factDocument], out[factAnchor] = documents("owned_by", "artifact"), documents("anchored_to", "artifact")
	case aQuestion:
		out[factAuthor] = canonical(person(g.by))
		out[factDocument], out[factAnchor], out[factBlock] = documents("owned_by", "artifact"), documents("anchored_to", "artifact"), documents("part_of", "artifact")
		out[factState] = canonical("open")
		if state, holds := g.newest("answer_state"); holds {
			out[factState] = canonical(state)
		}
		g.answer(out)
		out[factResolution] = nothing
		if resolution, holds := g.newest("resolution"); holds {
			out[factResolution] = resolutionText(object([]byte(resolution)))
		}
		followers := map[string]string{}
		for _, one := range g.present("followed_by", "session") {
			followers[one.to] = timeText(one.at)
		}
		out[factFollowers] = canonical(followers)
	case aQueuedRun:
		out[factConversation] = nothing
		if conversation, holds := g.newest("conversation"); holds && g.attributes["conversation"] == conversation {
			out[factConversation] = canonical(conversation)
		}
	case aShortAnswer:
		delete(out, factMade)
		out[factParts] = canonical(g.parts())
	}
	return out
}

func (g *graphItem) answer(out facts) {
	for _, fact := range []string{factSelected, factText, factAnswered, factAnswerer, factAct} {
		out[fact] = nothing
	}
	at, holds := g.newest("answered_at")
	if !holds {
		return
	}
	out[factAnswered], out[factSelected] = canonical(timeText(at)), "[]"
	if selected, holds := g.newest("selected"); holds {
		out[factSelected] = selectedText(selected)
	}
	if text, holds := g.newest("answer"); holds {
		out[factText] = canonical(text)
	}
	var users []string
	for _, one := range g.present("answered_by", "person") {
		users = append(users, one.to)
	}
	out[factAnswerer] = listed(users)
	if act, holds := g.newest("answer_act"); holds {
		out[factAct] = canonical(object([]byte(act)))
	}
}

type answerPart struct {
	Sequence   int64
	Name, Data string
	made       string
}

func (g *graphItem) parts() []answerPart {
	parts := []answerPart{}
	for _, one := range g.facts["frame"] {
		var part struct {
			Sequence int64           `json:"sequence"`
			Name     string          `json:"name"`
			Data     json.RawMessage `json:"data"`
		}
		if one.holds && one.toKind == "value" && json.Unmarshal([]byte(one.to), &part) == nil {
			parts = append(parts, answerPart{part.Sequence, part.Name, canonicalJSON(part.Data), timeText(one.at)})
		}
	}
	slices.SortStableFunc(parts, func(a, b answerPart) int { return int(a.Sequence - b.Sequence) })
	return parts
}

func shown(kind Word, held map[string]any, addresses map[string]string) facts {
	documents := func(ids ...any) string {
		var all []string
		for _, id := range ids {
			if id, is := id.(string); is && id != "" && !slices.Contains(all, addresses[id]) {
				all = append(all, addresses[id])
			}
		}
		return listed(all)
	}
	in := func(object map[string]any, key string) map[string]any {
		inner, _ := object[key].(map[string]any)
		return inner
	}
	at := func(object map[string]any, key string) string {
		text, _ := object[key].(string)
		return timeText(text)
	}
	switch kind {
	case aComment:
		row := in(held, "comment")
		return facts{
			factAuthor: canonical(person(in(row, "author"))), factMade: at(row, "created_at"),
			factDocument: documents(row["artifact_id"]), factAnchor: documents(in(row, "anchor")["artifact_id"]),
		}
	case aQuestion:
		row := in(held, "ask")
		block, quoted := in(row, "block_artifact")["id"], in(row, "anchor")["artifact_id"]
		if quoted == nil {
			quoted = block
		}
		out := facts{
			factAuthor: canonical(person(in(row, "author"))), factMade: at(row, "created_at"), factState: canonical(row["state"]),
			factDocument: documents(row["artifact_id"]), factAnchor: documents(quoted), factBlock: documents(block),
			factResolution: nothing, factSelected: nothing, factText: nothing, factAnswered: nothing, factAnswerer: nothing, factAct: nothing,
		}
		if answer := in(row, "answer"); answer != nil {
			user, _ := answer["user"].(string)
			out[factSelected], out[factText], out[factAnswered] = canonical(answer["selected"]), canonical(answer["text"]), canonical(at(answer, "at"))
			if answer["selected"] == nil {
				out[factSelected] = "[]"
			}
			out[factAnswerer] = listed([]string{lowered(user)})
			if act := in(answer, "act"); act != nil {
				out[factAct] = canonical(act)
			}
		}
		if resolution := in(row, "resolution"); resolution != nil {
			out[factResolution] = resolutionText(resolution)
		}
		followers := map[string]string{}
		list, _ := held["followers"].([]any)
		for _, one := range list {
			if one, is := one.(map[string]any); is {
				session, _ := one["session_id"].(string)
				followers[session] = at(one, "since")
			}
		}
		out[factFollowers] = canonical(followers)
		return out
	case aQueuedRun:
		return facts{factMade: at(held, "created_at"), factConversation: canonical(held["conversation"])}
	case aShortAnswer:
		parts, _ := held["parts"].([]answerPart)
		return facts{factParts: canonical(parts)}
	}
	return nil
}

func frames(raw []byte) (parts []answerPart) {
	for block := range strings.SplitSeq(string(raw), "\n\n") {
		var part answerPart
		numbered := false
		for line := range strings.SplitSeq(block, "\n") {
			key, value, _ := strings.Cut(line, ": ")
			switch key {
			case "id":
				numbered = json.Unmarshal([]byte(value), &part.Sequence) == nil && part.Sequence > 0
			case "event":
				part.Name = value
			case "data":
				part.Data = canonicalJSON([]byte(value))
			}
		}
		if numbered && part.Name != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func listed(ids []string) string {
	if len(ids) == 0 {
		return nothing
	}
	slices.Sort(ids)
	return canonical(ids)
}

func canonicalJSON(raw []byte) string {
	value, err := decoded(raw)
	if err != nil {
		return canonical(string(raw))
	}
	return canonical(value)
}

func selectedText(raw string) string {
	if text := canonicalJSON([]byte(raw)); text != nothing {
		return text
	}
	return "[]"
}

func person(actor map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range actor {
		if value != nil {
			out[key] = value
		}
	}
	return out
}

func resolutionText(resolution map[string]any) string {
	out := person(resolution)
	if at, is := out["at"].(string); is {
		out["at"] = timeText(at)
	}
	if actor, is := out["actor"].(map[string]any); is {
		out["actor"] = person(actor)
	}
	return canonical(out)
}

func timeText(text string) string {
	text = strings.Replace(text, " ", "T", 1)
	for _, zone := range []string{"Z", "+00:00", "+00"} {
		if whole, is := strings.CutSuffix(text, zone); is {
			if strings.Contains(whole, ".") {
				whole = strings.TrimRight(strings.TrimRight(whole, "0"), ".")
			}
			return whole + "Z"
		}
	}
	return text
}

func lowered(login string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, strings.Trim(login, " \t\n\v\f\r"))
}
