package searchkit

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func nameSearchHitDocuments(results []displaymodel.SearchResult) {
	for index := range results {
		scope := model.TextScope{Named: true}
		if results[index].Kind == "artifact" {
			scope.Document = results[index].ID
		}
		results[index].NamedDocument = model.NamedDocumentOf(scope)
	}
}

// readAfterPage completes a page's hits with what their asks, comments and files hold beyond the
// page's own statement: the marks of edited and deleted posts and, for a route
// (parameters.display), the asks' states and answers, the authors, and which files are longer than
// what a search reads of them. All of it comes from the one
// snapshot of openPageItems. The display trees are read once that snapshot has ended, since each is
// named by the hash of a text that the hits hold by then, and so is how far the list of long files reads
// those files, since the server reads it as itself, on another connection. A hit goes without that where it
// cannot be read in time, so that no search fails or waits long for the list.
func (s *Server) readAfterPage(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult) error {
	if len(results) == 0 {
		return nil
	}
	trace := SearchTraceOf(ctx)
	display := parameters.Display
	var trees *texttrees.Reader
	if display {
		nameSearchHitDocuments(results)
		trees = s.ReadDisplayTrees(ctx, parameters.Trees).ReadingOn(reads)
	}
	step := trace.start(searchStepPostMarks)
	var items *pageItems
	err := s.Hooks.BeforeSearchAskStatesForAPI(ctx, display)
	if err == nil {
		items, err = s.openPageItems(ctx, reads, parameters, results, display, trees)
	}
	step.endWith(ctx, SearchFailed(ctx, err))
	if err != nil {
		return err
	}
	defer items.reads.end(ctx)
	if !display {
		return nil
	}
	if items.atTheCut != nil {
		items.atTheCut.leaveOut(ctx, results, items.asksRead, parameters.Trees)
	}
	step = trace.start(searchStepDisplay)
	err = s.attachResolvedAnswers(ctx, items, trees)
	items.reads.end(ctx)
	if err == nil {
		if unread := s.markListedFiles(ctx, items); unread != nil && ctx.Err() == nil {
			slog.Warn("dispatch: a search does not say how far the list of long files reads its files", "error", unread)
		}
		trees.Resolve()
	}
	step.endWith(ctx, SearchFailed(ctx, err))
	return err
}

// FileBytesSearched is how many bytes of each uploaded file a search reads, and 0 for a search that
// reads no file: every one of a server that lets no file into the search table, one at a past time and
// one that leaves out documents.
func (s *Server) FileBytesSearched(parameters SearchParameters) int {
	if s.Deps.Store.FileSearch == store.FileSearchOff || parameters.Versions != nil || parameters.Kinds&(1<<searchDocumentKind) != 0 {
		return 0
	}
	return filetext.SearchLimit
}

type pageItems struct {
	hits                      map[[2]string]*displaymodel.SearchResult
	asks, comments, documents []string
	asksRead, asksResolved    []string
	longFiles                 []string
	atTheCut                  *asksAtTheCut
	reads                     searchReads
}

func pageItemsOf(results []displaymodel.SearchResult) *pageItems {
	items := &pageItems{hits: map[[2]string]*displaymodel.SearchResult{}}
	for index := range results {
		hit := &results[index]
		switch hit.Kind {
		case "ask":
			items.asks = append(items.asks, hit.ID)
		case "comment":
			items.comments = append(items.comments, hit.ID)
		case "document":
			items.documents = append(items.documents, hit.ID)
		default:
			continue
		}
		items.hits[[2]string{hit.Kind, hit.ID}] = hit
	}
	return items
}

// openPageItems reads the items of a page's hits in one read-only snapshot that reads the reader's
// access again, and leaves the snapshot open for the reads that depend on what it found. An item
// the reader may no longer read keeps what the page had and gets nothing newer.
func (s *Server) openPageItems(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult, display bool, trees *texttrees.Reader) (*pageItems, error) {
	items := pageItemsOf(results)
	posts, asked := len(items.comments) > 0, display && len(items.asks) > 0
	fileBytes := s.FileBytesSearched(parameters)
	files := display && fileBytes > 0 && len(items.documents) > 0
	if !posts && !asked && !files {
		return items, nil
	}
	snapshot, viewer, err := s.openSnapshot(ctx, reads)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	err = snapshot.queueBound(batch)
	if err == nil {
		if posts {
			credential, sees := refs.VisibilityArg(parameters.Who), access.VisibilityArgument(viewer)
			if display {
				batch.Queue(searchShownPostsQuery, items.comments, sees, credential).Query(items.attachShownPosts)
			} else {
				batch.Queue(searchPostMarksQuery, items.comments, sees).Query(items.stampSearchPostMarks)
			}
		}
		if asked {
			asks.QueueEndings(batch, items.asks, parameters.Who, viewer, func(found asks.Ended) {
				items.attachAskState(found, trees)
			})
		}
		if files {
			batch.Queue(searchLongFilesQuery, items.documents, access.VisibilityArgument(viewer), fileBytes).Query(items.markLongFiles(fileBytes))
		}
		if cut, atCut := asof.CutFrom(ctx); atCut && asked {
			items.atTheCut = queueAsksAtTheCut(batch, items.asks, cut)
		}
		err = s.SendInOneTrip(ctx, snapshot.tx, batch).Close()
	}
	if err != nil {
		snapshot.end(ctx)
		return nil, err
	}
	items.reads = snapshot
	return items, nil
}

func (p *pageItems) stampSearchPostMarks(rows pgx.Rows) error {
	for rows.Next() {
		var kind, id string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&kind, &id, &editedAt, &deletedAt, &deletedBy); err != nil {
			return fmt.Errorf("scan the marks of a search's post: %w", err)
		}
		if _, err := p.stampPostMarks(kind, id, editedAt, deletedAt, deletedBy); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the marks of the search's posts: %w", err)
	}
	return nil
}

func (p *pageItems) stampPostMarks(kind, id string, editedAt, deletedAt *time.Time, deletedBy []byte) (*displaymodel.SearchResult, error) {
	at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
	if err != nil {
		return nil, fmt.Errorf("the %s %s: %w", kind, id, err)
	}
	hit := p.hits[[2]string{kind, id}]
	hit.EditedAt, hit.DeletedAt, hit.DeletedBy = editedAt, at, by
	return hit, nil
}

func (p *pageItems) attachAskState(found asks.Ended, trees *texttrees.Reader) {
	p.asksRead = append(p.asksRead, found.ID)
	if found.State == asks.StateResolved {
		p.asksResolved = append(p.asksResolved, found.ID)
	}
	hit := p.hits[[2]string{"ask", found.ID}]
	hit.Ask = &displaymodel.SearchAsk{
		State:      found.State,
		Answer:     texttrees.NewAskAnswer(found.Answer, trees),
		Resolution: documentkit.NewAskResolutionWithTree(found.Resolution, trees),
	}
	hit.Author = &found.Author
	hit.NamedDocument = model.NamedDocumentOf(found.Scope)
}

func (p *pageItems) attachShownPosts(rows pgx.Rows) error {
	for rows.Next() {
		var kind, id string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		var author model.Actor
		var scope *string
		if err := rows.Scan(&kind, &id, &editedAt, &deletedAt, &deletedBy, &author, &scope); err != nil {
			return fmt.Errorf("scan search hit author: %w", err)
		}
		hit, err := p.stampPostMarks(kind, id, editedAt, deletedAt, deletedBy)
		if err != nil {
			return err
		}
		hit.Author = &author
		hit.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load search hit authors: %w", err)
	}
	return nil
}

func (p *pageItems) markLongFiles(searched int) func(pgx.Rows) error {
	return func(rows pgx.Rows) error {
		var id string
		var size int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &size}, func() error {
			hit := p.hits[[2]string{"document", id}]
			hit.FileBytesSearched, hit.FileSize = searched, size
			p.longFiles = append(p.longFiles, id)
			return nil
		}); err != nil {
			return fmt.Errorf("read which files of the search are longer than it reads: %w", err)
		}
		return nil
	}
}

const searchListedFilesQuery = `
		select f.artifact_id::text from file_text f
		where f.artifact_id = any($1::uuid[]) and f.state = 'text'
		  and exists (select from file_text_pieces p where p.artifact_id = f.artifact_id and p.number = f.number)`

const listedFilesBound = 500 * time.Millisecond

func (s *Server) markListedFiles(ctx context.Context, items *pageItems) error {
	if len(items.longFiles) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*listedFilesBound)
	defer cancel()
	var listed []string
	err := readLongFiles(ctx, s.Deps.Store, min(items.reads.left(), listedFilesBound), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, searchListedFilesQuery, items.longFiles)
		if err != nil {
			return err
		}
		listed, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return fmt.Errorf("read which files the list of long files reads: %w", err)
	}
	for _, id := range listed {
		items.hits[[2]string{"document", id}].FileBytesListed = filetext.TextLimit
	}
	return nil
}

func (s *Server) attachResolvedAnswers(ctx context.Context, items *pageItems, trees *texttrees.Reader) error {
	if len(items.asksResolved) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	if err := items.reads.queueBound(batch); err != nil {
		return fmt.Errorf("load search ask answers: %w", err)
	}
	given := asks.QueueAnswersUnchecked(ctx, batch, items.asksResolved)
	if err := s.SendInOneTrip(ctx, items.reads.tx, batch).Close(); err != nil {
		return fmt.Errorf("load search ask answers: %w", err)
	}
	answers := given()
	for _, id := range items.asksResolved {
		if history := answers[id]; len(history) > 0 {
			items.hits[[2]string{"ask", id}].Ask.Answer = texttrees.NewAskAnswer(&history[len(history)-1], trees)
		}
	}
	return nil
}

var searchLongFilesQuery = `
		select a.id::text, v.size from artifacts a
		  join file_text f on f.artifact_id = a.id and f.state = 'text'
		  join artifact_versions v on v.artifact_id = f.artifact_id and v.number = f.number
		where a.id = any($1::uuid[]) and v.size > $3 and ` + access.DocumentClause("a", "$2")

var searchPostMarksQuery = `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by from comments c
		where c.id = any($1::uuid[]) and (c.edited_at is not null or c.deleted_at is not null)
		  and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2")

var searchShownPostsQuery = `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by, c.author, ` + refs.ScopeColumn("comment", "c.id", "$3") + ` from comments c
		where c.id = any($1::uuid[]) and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2")
