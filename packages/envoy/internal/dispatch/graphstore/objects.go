package graphstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	KindIssue    = "issue"
	KindArtifact = "artifact"
	KindAsk      = "ask"
	KindMessage  = "message"
)

const (
	SupertagIssue    = "issue"
	SupertagDocument = "document"
	SupertagAsk      = "ask"
	SupertagMessage  = "message"
)

func PartySession(id string) string { return party(KindSession, id) }

func party(kind, id string) string { return kind + ":" + id }

func IssueNode(key, project string, who model.Actor, at time.Time) Node {
	return objectNode(KindIssue, key, SupertagIssue, project, nil, who, at)
}

// AttributeRequirementsAsNodes is the value of an issue node that holds its requirements and checks
// as nodes alone. Once true it is never taken back.
const AttributeRequirementsAsNodes = "requirements_as_nodes"

// RequirementsAsNodesSQL is true where the newest requirements_as_nodes value of the issue node whose
// id is the SQL expression issue is asserted and true, read through the out-direction index of the
// tuple log (graph_tuples_values).
func RequirementsAsNodesSQL(issue string) string {
	return `coalesce((select t.asserted and t.to_id = 'true' from graph_tuples t
		where t.from_kind = '` + KindIssue + `' and t.from_id = ` + issue + `
		and t.kind = '` + AttributeRequirementsAsNodes + `' and t.to_kind = '` + KindValue + `'
		order by t.seq desc limit 1), false)`
}

func RequirementsAsNodes(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var marked bool
	if err := q.QueryRow(ctx, `select `+RequirementsAsNodesSQL("$1::text"), issue).Scan(&marked); err != nil {
		return false, fmt.Errorf("read whether %s holds its requirements as nodes: %w", issue, err)
	}
	return marked, nil
}

func ArtifactNode(refKey, project, session string, who model.Actor, at time.Time) Node {
	project, parties := SessionScope(project, session)
	return objectNode(KindArtifact, refKey, SupertagDocument, project, parties, who, at)
}

func SessionScope(project, session string) (string, []string) {
	if project == "" && session != "" {
		return "", []string{PartySession(session)}
	}
	return project, nil
}

func AskNode(id, project string, parties []string, who model.Actor, at time.Time) Node {
	return objectNode(KindAsk, id, SupertagAsk, project, parties, who, at)
}

func MessageNode(id, project string, parties []string, who model.Actor, at time.Time) Node {
	return objectNode(KindMessage, id, SupertagMessage, project, parties, who, at)
}

func objectNode(kind, id, supertag, project string, parties []string, who model.Actor, at time.Time) Node {
	return Node{
		Kind: kind, ID: id, Supertag: supertag,
		Visibility: VisibilityProject, State: StateLive,
		Project: project, Parties: parties,
		MadeAt: at, MadeBy: who, SourceEvent: NoEvent,
		Restates: true,
	}
}

func Created(node Node) Node {
	node.Changed = true
	return node
}

func ArtifactRefKey(issueKey, projectKey, session, slug string) string {
	switch {
	case issueKey != "":
		return issueKey + "/" + slug
	case projectKey != "":
		return projectKey + "/" + slug
	default:
		return "agent/" + session + "/" + slug
	}
}

func StatementTime(ctx context.Context, q store.Queryer, kind, id string) (time.Time, error) {
	var at time.Time
	if err := q.QueryRow(ctx, `
		select greatest(clock_timestamp(), (
			select max(at) + interval '1 microsecond' from graph_tuples where from_kind = $1 and from_id = $2))
	`, kind, id).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("read the time of a write of %s/%s: %w", kind, id, err)
	}
	return at.UTC(), nil
}

func PartiesValue(parties []string) (string, error) {
	if len(parties) == 0 {
		return "", nil
	}
	for _, party := range parties {
		if party == "" || strings.IndexFunc(party, unicode.IsSpace) >= 0 {
			return "", fmt.Errorf("party %q: %w", party, ErrBadParty)
		}
	}
	sorted := slices.Clone(parties)
	slices.Sort(sorted)
	return strings.Join(slices.Compact(sorted), " "), nil
}

var ErrBadParty = errors.New("a party is empty or holds white space")

func scopeColumns(project *string, parties []string) (*string, *string, error) {
	var projectColumn, partiesColumn *string
	if *project != "" {
		projectColumn = project
	}
	value, err := PartiesValue(parties)
	if err != nil {
		return nil, nil, err
	}
	if value != "" {
		held := value
		partiesColumn = &held
	}
	return projectColumn, partiesColumn, nil
}

func ScopeOf(ctx context.Context, q store.Queryer, issueKey, artifactID *string) (project string, parties []string, err error) {
	return scanScope(q.QueryRow(ctx, `select `+scopeRead, issueKey, artifactID))
}

func QueueScopeOf(b *pgx.Batch, issueKey, artifactID *string, project *string, parties *[]string) {
	b.Queue(`select `+scopeRead, issueKey, artifactID).QueryRow(func(row pgx.Row) error {
		var err error
		*project, *parties, err = scanScope(row)
		return err
	})
}

func scanScope(row pgx.Row) (project string, parties []string, err error) {
	var projectKey, session *string
	if err := row.Scan(&projectKey, &session); err != nil {
		return "", nil, fmt.Errorf("read the project of what an item belongs to: %w", err)
	}
	project, parties = rowScope(projectKey, session)
	return project, parties, nil
}

func CommentScopeOf(ctx context.Context, q store.Queryer, commentID string, issueKey, artifactID *string) (stored bool, project string, parties []string, err error) {
	var projectKey, session *string
	if err := q.QueryRow(ctx, `select (select node_kind is not null from comments where id = $3), `+scopeRead,
		issueKey, artifactID, commentID).Scan(&stored, &projectKey, &session); err != nil {
		return false, "", nil, fmt.Errorf("read whether the comment %s names its node, and the project of what it belongs to: %w", commentID, err)
	}
	project, parties = rowScope(projectKey, session)
	return stored, project, parties, nil
}

const scopeRead = `coalesce((select project_key from issues where key = $1), a.project_key), a.session_id
		from (select 1) as one
		left join artifacts a on a.id = $2::uuid`

func rowScope(projectKey, session *string) (project string, parties []string) {
	var owner, conversation string
	if projectKey != nil {
		owner = *projectKey
	}
	if session != nil {
		conversation = *session
	}
	return SessionScope(owner, conversation)
}

func ThreadParties(rootAuthor model.Actor, rootTarget *string) []string {
	var parties []string
	if kind, id, ok := AuthorOf(rootAuthor); ok {
		parties = append(parties, party(kind, id))
	}
	if rootTarget != nil && *rootTarget != "" {
		parties = append(parties, *rootTarget)
	}
	return parties
}
