package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestDispatchReaderReadsAShortenedBlockText(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	value := strings.Repeat("The read role gets the whole old text. ", 150)
	artifact := blockRangeDocument(t, s, "# Heading\n\n"+value)
	markBlockRange(t, s, artifact, "block", value, "# Heading\n\n")
	tx := readerTx(t, s)
	role := readerProbeRole(t, tx)
	child, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	readerSQL(t, child, "set local role "+role)
	var got string
	if err := child.QueryRow(t.Context(), `select text from public.document_block_history
		where artifact_id = $1 and block_id = 'block'`, artifact).Scan(&got); err != nil || got != value {
		t.Fatalf("read a shortened text as dispatch_reader: %d bytes, %v, want %d bytes", len(got), err, len(value))
	}
	if err := child.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	readerSQL(t, tx, "revoke select (shortened_offset, shortened_length, shortened_sha256, shortened_opening, shortened_version) on public.document_block_texts from dispatch_reader")
	query := fmt.Sprintf("select text from public.document_block_history where artifact_id = '%s' and block_id = 'block'", artifact)
	if err := readAs(t, tx, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("control without the mark's grants: %v, want insufficient_privilege", err)
	}
}
