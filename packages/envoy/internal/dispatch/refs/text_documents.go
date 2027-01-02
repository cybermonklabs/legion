package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TextSource is one text: an item of one of QuestionSourceKinds, and its whole id.
type TextSource struct{ Kind, ID string }

var textTables = []struct {
	kind, table string
	sees        func(alias, viewerParam string) string
}{
	{"ask", "asks", access.ItemClause},
	{"comment", "comments", access.ItemClause},
	{"message", "messages", access.MessageClause},
}

// QueueTextDocuments finds the document of each text, in one statement for each kind of text. found has
// no text that caller may not see, and none that belongs to no document. The project of a document that
// it names can still be one that caller may not see. Each statement works out what caller may see, and it
// is kept (access.KeepReader).
func QueueTextDocuments(ctx context.Context, b *pgx.Batch, caller model.Actor, texts []TextSource, found map[TextSource]string) error {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return err
	}
	ids := map[string][]string{}
	for _, text := range texts {
		if text.Kind == "artifact" {
			found[text] = text.ID
			continue
		}
		ids[text.Kind] = append(ids[text.Kind], text.ID)
	}
	who := caller.Recorded()
	for _, of := range textTables {
		if len(ids[of.kind]) == 0 {
			continue
		}
		var args queryArgs
		b.Queue(`with sight as materialized (select `+access.ResolveArgumentSQL(args.param(credential))+` as arg)
			select sight.arg, texts.id, texts.document
			from sight left join lateral (
				select t.id::text, `+ScopeColumn(of.kind, `t.id`, args.reader(&who))+`
				from `+of.table+` t
				where t.id = any(`+args.param(ids[of.kind])+`::uuid[]) and `+of.sees("t", "sight.arg")+`
			) texts (id, document) on true`, args.values...).Query(func(rows pgx.Rows) error {
			var sight, reading []byte
			var id, document *string
			_, err := pgx.ForEachRow(rows, []any{&sight, &id, &document}, func() error {
				reading = sight
				if id != nil && document != nil {
					found[TextSource{Kind: of.kind, ID: *id}] = *document
				}
				return nil
			})
			if err != nil {
				return err
			}
			return access.KeepArgument(ctx, reading)
		})
	}
	return nil
}
