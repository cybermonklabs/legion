package delivery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RowReader is who reads the stored rows of a repository: the projects that they see, whether those are all that there are,
// and whether they are open, which a limited member is not.
type RowReader struct {
	Projects     []string
	EveryProject bool
	Open         bool
}

// SeesEveryRow says that no stored row of a repository is hidden from the reader.
func (r RowReader) SeesEveryRow() bool { return r.EveryProject && r.Open }

var repositoryClosedQuery = `
	with ` + itemRepositoryNames + `
	select not ` + store.RepositoryOpenedSQL("stored.names", "$2") + `
		and ($3 or ` + store.RepositoryNamedByHiddenSQL("stored.names", "unseen.projects") + `)
	from (select array(select regexp_replace(n.name, '\.git$', '') || ending.text from names n cross join (values (''), ('.git')) ending (text)) as names offset 0) stored
	cross join (select array(select p.key from projects p where p.key <> all($2::text[])) as projects offset 0) unseen`

// RepositoryClosed says whether the stored rows of repository are closed to reader, by any name that it has. They are where no
// project that the reader sees opens it, and a project hidden from them names it. To a limited member they are closed also
// where nobody names it. q must see the rows of every project, in the snapshot that established the reader's projects.
func RepositoryClosed(ctx context.Context, q store.Queryer, repository string, reader RowReader) (closed bool, err error) {
	if reader.SeesEveryRow() {
		return false, nil
	}
	if err := q.QueryRow(ctx, repositoryClosedQuery, refs.RepoKey(repository), nonNil(reader.Projects), !reader.Open).Scan(&closed); err != nil {
		return false, fmt.Errorf("read whether the rows of %s are closed to the reader: %w", repository, err)
	}
	return closed, nil
}
