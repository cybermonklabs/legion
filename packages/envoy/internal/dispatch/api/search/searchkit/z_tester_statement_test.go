package searchkit

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestZStatement(t *testing.T) {
	cut := time.Date(2026, 11, 15, 7, 1, 28, 123456000, time.UTC)
	versions := store.TextVersions{Cut: cut}
	literal := searchAsOfLiteral(versions)
	texts := map[string]string{
		"words-documents": searchAsOfWordsQuery(versions, searchDocumentsAlone),
		"documents-list": searchQOpener(5, true) + "document_matched as materialized (\n" + searchAsOfMatchedDocuments(literal) +
			"\n)\nselect m.id, m.created_at, m.r from document_matched m order by m.r desc, m.created_at desc, m.id",
		"documents-filtered": searchQOpener(5, true) + "document_legs (kind, leg, issue_key, owner_id, artifact_id, id, block_id, body, covers, title, status, project, slug, name, updated_at, own_lead, r) as materialized (\n" +
			searchAsOfDocumentLegs(literal) + "\n)\nselect m.id, m.updated_at, m.r from document_legs m order by m.r desc, m.updated_at desc, m.id",
	}
	for name, text := range texts {
		bound, err := asof.Bind(text, asof.CutAt(cut))
		if err != nil {
			t.Fatal(err)
		}
		var packed bytes.Buffer
		w := gzip.NewWriter(&packed)
		if _, err := w.Write([]byte(bound)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		whole := base64.StdEncoding.EncodeToString(packed.Bytes())
		for part := 0; len(whole) > 0; part++ {
			n := min(2000, len(whole))
			fmt.Printf("\nZPRINT %s %03d %s\n", name, part, whole[:n])
			whole = whole[n:]
		}
	}
}
