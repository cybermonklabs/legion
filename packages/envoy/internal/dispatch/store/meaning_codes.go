package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The two window kinds that have meaning codes (migration 20261210033016): a comment's windows and
// a document's.
const (
	MeaningCodeComment  = "comment_block"
	MeaningCodeDocument = "document_block"
)

// MeaningCodeKinds is both kinds, in the order the fill takes them: the words the checks on
// meaning_codes_sets.kind and meaning_halfvecs.kind admit.
var MeaningCodeKinds = []string{MeaningCodeComment, MeaningCodeDocument}

// The two stores a vector set's windows live in, as meaning_codes_sets.store names them.
const (
	MeaningCodeStoreEmbeddings = "embeddings"
	MeaningCodeStoreSetRows    = "embedding_set_rows"
)

// MeaningCodeStores is both stores: the words the check on meaning_codes_sets.store admits.
var MeaningCodeStores = []string{MeaningCodeStoreEmbeddings, MeaningCodeStoreSetRows}

// MeaningCodeSet is one vector set's meaning codes, as its row of meaning_codes_sets registers
// them: the tables that hold each window's binary key and half-precision vector, and the store
// they are kept from (meaning_codes_create_set, migration 20261210033016, which makes every set's
// tables, the current set's through migration 20261210033017).
type MeaningCodeSet struct {
	// Suffix ends the name of each of the set's tables: "" for the current set, "_s" and the set's
	// id for a set of embedding_set_rows.
	Suffix string
	// SetID is the set's id among the vector sets, nil for the current set where none is
	// registered.
	SetID *int64
	// Store is the table the set's windows live in: MeaningCodeStoreEmbeddings or
	// MeaningCodeStoreSetRows.
	Store string
	// Identity is the model each of the set's rows carries: "" for the embeddings store, whose
	// rows carry their own model, and the set's identity for embedding_set_rows, whose rows carry
	// none.
	Identity string
	// Dimension is the length of the set's vectors, and so of each key in bits.
	Dimension int
}

// CodeTable is the table of the set's codes of kind (MeaningCodeComment or MeaningCodeDocument),
// quoted for a statement.
func (set MeaningCodeSet) CodeTable(kind string) string {
	name := "meaning_codes_comment"
	if kind == MeaningCodeDocument {
		name = "meaning_codes_document"
	}
	return pgx.Identifier{"public", name + set.Suffix}.Sanitize()
}

// HalfvecTable is the table of the set's half-precision vectors and covered blocks, quoted for a
// statement.
func (set MeaningCodeSet) HalfvecTable() string {
	return pgx.Identifier{"public", "meaning_halfvecs" + set.Suffix}.Sanitize()
}

// ErrMeaningCodeSetUnknown is a set that meaning_codes_sets does not register.
var ErrMeaningCodeSetUnknown = errors.New("no meaning codes are registered for the vector set")

// meaningCodeSetColumns are the columns of meaning_codes_sets a MeaningCodeSet is read from, in
// scanMeaningCodeSet's order.
const meaningCodeSetColumns = `suffix, set_id, store, coalesce(identity, ''), dimension`

func scanMeaningCodeSet(row pgx.Row, set *MeaningCodeSet, more ...any) error {
	return row.Scan(append([]any{&set.Suffix, &set.SetID, &set.Store, &set.Identity, &set.Dimension}, more...)...)
}

// MeaningCodeSetFor answers the meaning codes of the vector set whose id is setID, nil for the
// current set where no vector set is registered. A set it does not register answers
// ErrMeaningCodeSetUnknown, and a database without the registry answers
// ErrMeaningCodesProgressGone.
func (s *Store) MeaningCodeSetFor(ctx context.Context, setID *int64) (MeaningCodeSet, error) {
	var set MeaningCodeSet
	err := scanMeaningCodeSet(s.Pool.QueryRow(ctx,
		`select `+meaningCodeSetColumns+` from meaning_codes_sets where set_id is not distinct from $1`, setID), &set)
	if errors.Is(err, pgx.ErrNoRows) {
		return MeaningCodeSet{}, fmt.Errorf("%w (set id %s)", ErrMeaningCodeSetUnknown, setIDText(setID))
	}
	if err != nil {
		return MeaningCodeSet{}, fmt.Errorf("read the meaning codes of the vector set %s: %w", setIDText(setID),
			progressRowGone(ErrMeaningCodesProgressGone, err))
	}
	return set, nil
}

func setIDText(setID *int64) string {
	if setID == nil {
		return "null"
	}
	return fmt.Sprint(*setID)
}

// MeaningCodesDifferences compares set's codes and half-precision rows with what they should
// hold, read from the set's store and meaning_code_owner: one row for each window of either kind
// whose vector, model and embedded_at are there and whose owner is, with its owner's facts, its
// key, its half-precision vector and its covers. It answers one line for each key that differs -
// "<kind> <id>: missing", "extra", or "differs" with the columns - by kind and key, none where
// the tables hold exactly that. It reads every vector of the set's windows, so it is a check for a
// test or for a restored copy of the corpus, not for a request or production
// (this package's README.md, "Meaning codes", gives the four counts an operator reads instead).
func (s *Store) MeaningCodesDifferences(ctx context.Context, set MeaningCodeSet) ([]string, error) {
	source := sourceOf(set, 1)
	dimension := fmt.Sprint(set.Dimension)
	actual := func(kind string) string {
		return `select '` + kind + `'::text as kind, coalesce(c.id, h.id) as id, c.owner_id, c.issue_key, c.project_key,
		               c.author_id, c.author_kind, c.model, c.embedded_at, c.bits, h.embedding, h.covers
		          from ` + set.CodeTable(kind) + ` c
		          full join (select * from ` + set.HalfvecTable() + ` where kind = '` + kind + `') h on h.id = c.id`
	}
	rows, err := s.Pool.Query(ctx, `
		with expected as (
			select e.kind, e.id, o.owner_id, o.issue_key, o.project_key, o.author_id, o.author_kind, `+source.model+` as model, e.embedded_at,
			       public.binary_quantize(e.embedding)::bit(`+dimension+`) as bits,
			       e.embedding::public.halfvec(`+dimension+`) as embedding, e.covers
			  from `+source.table+` e cross join lateral public.meaning_code_owner(e.kind, e.id) o
			 where `+source.inSet+`e.kind in ('comment_block', 'document_block') and `+source.vectorKept+`
		), actual as (`+actual(MeaningCodeComment)+` union all `+actual(MeaningCodeDocument)+`)
		select coalesce(x.kind, a.kind) || ' ' || coalesce(x.id, a.id) || ': ' ||
		       case when a.id is null then 'missing'
		            when x.id is null then 'extra'
		            else 'differs in ' || concat_ws(', ',
		                   case when x.owner_id is distinct from a.owner_id then 'owner_id' end,
		                   case when x.issue_key is distinct from a.issue_key then 'issue_key' end,
		                   case when x.project_key is distinct from a.project_key then 'project_key' end,
		                   case when x.author_id is distinct from a.author_id then 'author_id' end,
		                   case when x.author_kind is distinct from a.author_kind then 'author_kind' end,
		                   case when x.model is distinct from a.model then 'model' end,
		                   case when x.embedded_at is distinct from a.embedded_at then 'embedded_at' end,
		                   case when x.bits is distinct from a.bits then 'bits' end,
		                   case when x.embedding is distinct from a.embedding then 'embedding' end,
		                   case when x.covers is distinct from a.covers then 'covers' end)
		       end
		  from expected x full join actual a on a.kind = x.kind and a.id = x.id
		 where (x.owner_id, x.issue_key, x.project_key, x.author_id, x.author_kind, x.model, x.embedded_at, x.bits, x.embedding, x.covers)
		       is distinct from (a.owner_id, a.issue_key, a.project_key, a.author_id, a.author_kind, a.model, a.embedded_at, a.bits, a.embedding, a.covers)
		    or a.id is null or x.id is null
		 order by 1`, source.args...)
	if err != nil {
		return nil, fmt.Errorf("compare the meaning codes of set %q with their source: %w", set.Suffix, err)
	}
	differences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("compare the meaning codes of set %q with their source: %w", set.Suffix, err)
	}
	return differences, nil
}
