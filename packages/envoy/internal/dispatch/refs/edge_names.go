package refs

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

const (
	edgeAnswers   = "answers"
	edgeRepliesTo = "replies_to"
)

func olderEdgeName(kind, from, to string) string {
	for _, edge := range blockwire.RenamedEdges {
		if edge.New == kind && edge.Ends == (blockwire.EdgeEnds{From: from, To: to}) {
			return edge.Old
		}
	}
	return kind
}

func edgesByOldNames(query Query, arms string, args *[]any) string {
	held := slices.Clone(query.Kinds)
	var renames []string
	for _, edge := range blockwire.RenamedEdges {
		near, far := edge.Ends.To, edge.Ends.From
		if query.Direction == "out" {
			near, far = far, near
		}
		if near != query.Kind || len(query.Kinds) > 0 && !slices.Contains(query.Kinds, edge.Old) && !slices.Contains(query.Kinds, edge.New) {
			continue
		}
		test := ` and held.other_kind = '` + far + `' and held.at_block is null`
		if edge.Old == edgeAnswers {
			answered, read := answeredByRow(query)
			if !read {
				continue
			}
			test += ` and ` + answered
		}
		renames = append(renames, `when held.kind = '`+edge.New+`'`+test+` then '`+edge.Old+`'`)
		if slices.Contains(held, edge.Old) && !slices.Contains(held, edge.New) {
			held = append(held, edge.New)
		}
	}
	if len(renames) == 0 {
		return arms
	}
	rows := `select `
	if readsAnswersAlone(query) {
		rows += `distinct `
	}
	rows += `case ` + strings.Join(renames, ` `) + ` else held.kind end, held.other_kind, held.other_id, held.created_at, held.source_seq, held.at_block, held.dependency_kind
		from (` + arms + `) as held (kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind)`
	if len(held) > 0 {
		*args = append(*args, held)
		rows += ` where held.kind = any($` + strconv.Itoa(len(*args)) + `)`
	}
	return rows
}

func answeredByRow(query Query) (string, bool) {
	if _, comment := itemRead(query); !comment || !listsEdges(query, edgeAnswers) {
		return "", false
	}
	besideHead := ""
	if listsEdges(query, edgeRepliesTo) {
		besideHead = ` and c.reply_to is distinct from c.answers`
	}
	if query.Direction == "out" {
		return `held.other_id = (select c.answers::text from comments c where c.id = $2::uuid` + besideHead + `)`, true
	}
	return `held.other_id in (select c.id::text from comments c where c.answers::text = ` + nodeIDParam + besideHead + `)`, true
}

func readsAnswersAlone(query Query) bool {
	return query.Kind == "comment" && listsEdges(query, edgeAnswers) && !listsEdges(query, edgeRepliesTo)
}

func listsEdges(query Query, kind string) bool {
	return (len(query.Kinds) == 0 || slices.Contains(query.Kinds, kind)) && !slices.Contains(query.ExcludeKinds, kind)
}
