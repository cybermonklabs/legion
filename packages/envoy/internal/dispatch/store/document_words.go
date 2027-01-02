package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// DocumentWithoutWordRows names a document whose rows in document_words are not those of its newest version, Number.
// First is whether it has no rows that count, of any version: then it belongs to the first fill of the table.
type DocumentWithoutWordRows struct {
	ArtifactID string
	Number     int
	First      bool
}

// DocumentsWithoutWordRowsLimit is how many documents one read of DocumentsWithoutWordRows answers at most.
const DocumentsWithoutWordRowsLimit = 32

var documentsWithoutWordRowsQuery = `
	select d.artifact_id::text, d.number, d.words_version is null
	  from document_search d
	 where d.search is not null and d.words_version is distinct from d.number and (d.words_version is null) = $1
	   and d.artifact_id <> all($2::uuid[])
	   and (select ` + versions.SearchOf("v") + ` is not null from artifact_versions v where v.artifact_id = d.artifact_id and v.number = d.number)
	 limit $3`

// DocumentsWithoutWordRows reads documents whose newest version has its search words and not its rows in document_words,
// DocumentsWithoutWordRowsLimit at most, and leaves out those of beside. With first it reads the documents of the first
// fill, and without it those that were saved since. It reads document_search whole where it finds few: each save and each
// step changes what it looks for, so an index for it would cost every one of these writes more than the read costs. A
// document whose newest version is gone or has no words by now is left out, because StoreDocumentWords cannot store it,
// and it would stand before the others in each read.
func (s *Store) DocumentsWithoutWordRows(ctx context.Context, first bool, beside ...string) ([]DocumentWithoutWordRows, error) {
	rows, err := s.Pool.Query(ctx, documentsWithoutWordRowsQuery, first, append([]string{}, beside...), DocumentsWithoutWordRowsLimit)
	if err != nil {
		return nil, fmt.Errorf("read the documents without their rows in document_words: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DocumentWithoutWordRows])
	if err != nil {
		return nil, fmt.Errorf("read the documents without their rows in document_words: %w", err)
	}
	return documents, nil
}

// DocumentWordsFillLease is the lease of each transaction that stores the rows of a document of the first fill, so that
// one process fills at a time.
const DocumentWordsFillLease = "document-words-fill"

var (
	numberDocumentWordsQuery = `
	select coalesce((select d.words_no from artifact_versions made
	                  where made.artifact_id = d.artifact_id and made.number = d.words_version
	                    and ` + versions.SearchOf("made") + ` is not null), nextval('document_words_no'))::integer
	  from document_search d
	  join artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number
	 where d.artifact_id = $1::uuid and d.number = $2 and d.words_version is distinct from d.number and ` + versions.SearchOf("v") + ` is not null`

	wordsOfTheirVersionQuery = `
	           select u.lexeme, u.positions, u.weights
	             from document_search d
	             join artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.words_version
	            cross join lateral unnest(` + versions.SearchOf("v") + `) u
	            where d.artifact_id = $1::uuid`

	wordsOfTheNewestVersionQuery = `
	           select u.lexeme, u.positions, u.weights
	             from artifact_versions v
	            cross join lateral unnest(` + versions.SearchOf("v") + `) u
	            where v.artifact_id = $1::uuid and v.number = $2`

	deleteDocumentWordsQuery = `
	delete from document_words w
	 using (` + wordsOfTheirVersionQuery + `
	           except` + wordsOfTheNewestVersionQuery + `) changed
	 where w.word = changed.lexeme collate "C" and w.no = $3`

	insertDocumentWordsQuery = `
	insert into document_words (word, no, places)
	select u.lexeme, $3, case
	         when u.positions is null then ''
	         when 'D' = all (u.weights) then array_to_string(u.positions[place:place + 63], ',')
	         else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n)
	                 from unnest(u.positions[place:place + 63], u.weights[place:place + 63]) with ordinality p (at, weight, n))
	       end
	  from (` + wordsOfTheNewestVersionQuery + `
	           except` + wordsOfTheirVersionQuery + `) u
	  cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) place`

	switchDocumentWordsQuery = `
	update document_search set words_no = $3, words_version = $2 where artifact_id = $1::uuid and number = $2`
)

// SearchOfDocumentWords is the aggregate that makes a search list of the rows of document_words under the name rows: the
// words and places that insertDocumentWordsQuery took from one. It leaves out a row whose word is null.
func SearchOfDocumentWords(rows string) string {
	return `string_agg('''' || replace(replace(` + rows + `.word, '\', '\\'), '''', '''''') || ''''
	         || case when ` + rows + `.places = '' then '' else ':' || ` + rows + `.places end, ' ')::tsvector`
}

// StoreDocumentWords makes the rows of a document in document_words those of its newest version, a row for each word. It
// answers whether it did: not where another transaction works on the document or, for the first fill, on any document, and
// not where the document has its rows by now or a newer version than Number.
//
// It compares the words of two versions: of the one that the rows were made from, however many versions behind that is,
// and of the newest. It writes the rows of the words that differ in their places or weights, and touches no other. The
// document keeps the number of its rows. The index of the table is sorted by word and then by number, so a new row takes
// the room of an old one. With a new number for each version, every new row would go to the end of its word, and the room
// of the old rows would stay empty. Where the version that the rows were made from is gone or has no stored words, nothing
// tells which rows there are. The document then gets a new number, and every row is written.
//
// It all happens in one transaction, which holds the document's own lock (advisorystore.DocumentWords). document_search
// names the version last: that locks the row which the next save of the document writes, so the save waits for no more
// than that statement and the commit. Where such a save came first, document_search names a newer version, and the whole
// transaction is rolled back.
func (s *Store) StoreDocumentWords(ctx context.Context, document DocumentWithoutWordRows) (stored bool, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		held, err := holdDocumentWords(ctx, tx, document)
		if err != nil || !held {
			return err
		}
		var no int32
		if err := tx.QueryRow(ctx, numberDocumentWordsQuery, document.ArtifactID, document.Number).Scan(&no); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return fmt.Errorf("number the rows: %w", err)
		}
		if _, err := tx.Exec(ctx, deleteDocumentWordsQuery, document.ArtifactID, document.Number, no); err != nil {
			return fmt.Errorf("delete the rows of the words that changed: %w", err)
		}
		if _, err := tx.Exec(ctx, insertDocumentWordsQuery, document.ArtifactID, document.Number, no); err != nil {
			return fmt.Errorf("insert the rows of the words that changed: %w", err)
		}
		named, err := tx.Exec(ctx, switchDocumentWordsQuery, document.ArtifactID, document.Number, no)
		if err != nil {
			return fmt.Errorf("name the version of the rows: %w", err)
		}
		if named.RowsAffected() == 0 {
			return errNewerVersion
		}
		stored = true
		return nil
	})
	switch {
	case errors.Is(err, errNewerVersion):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store the words of version %d of document %s in document_words: %w", document.Number, document.ArtifactID, err)
	}
	return stored, nil
}

var errNewerVersion = errors.New("the document has a newer version")

func holdDocumentWords(ctx context.Context, tx pgx.Tx, document DocumentWithoutWordRows) (bool, error) {
	if document.First {
		if held, err := duty.TryTransactionLease(ctx, tx, DocumentWordsFillLease); err != nil || !held {
			return false, err
		}
	}
	held, err := advisorystore.TryDocumentWords(document.ArtifactID).Try(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("try the document's lock: %w", err)
	}
	return held, nil
}

// WrittenLog is how many bytes of write-ahead log the whole server has written since its database was made.
func (s *Store) WrittenLog(ctx context.Context) (written int64, err error) {
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint`).Scan(&written); err != nil {
		return 0, fmt.Errorf("read how much write-ahead log the server has written: %w", err)
	}
	return written, nil
}
