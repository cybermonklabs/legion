package searchkit

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestZStatement(t *testing.T) {
	cut := time.Date(2026, 11, 15, 7, 1, 28, 123456000, time.UTC)
	versions := store.TextVersions{Cut: cut}
	const noDocuments = SearchKinds(1) << searchDocumentKind
	texts := map[string]string{
		"words-documents":         searchAsOfWordsQuery(versions, searchDocumentsAlone),
		"words-others":            searchAsOfWordsQuery(versions, noDocuments),
		"alone-whole":             searchAsOfKeywordQuery(versions, true, 0, true),
		"alone-filtered":          searchAsOfKeywordQuery(versions, false, 0, true),
		"keyword-whole":           searchAsOfQuery(versions, true, 0),
		"keyword-filtered":        searchAsOfQuery(versions, false, 0),
		"page-held":               searchAsOfHeldPageQuery(versions, 0),
		"meaning-whole":           searchAsOfMeaningQuery(versions, true, 0),
		"meaning-filtered":        searchAsOfMeaningQuery(versions, false, 0),
		"meaning-scoped":          searchAsOfMeaningScopedQuery(versions, true, 0),
		"meaning-scoped-filtered": searchAsOfMeaningScopedQuery(versions, false, 0),
	}
	for at, read := range searchNearestParts(0) {
		texts["nearest-every-"+strconv.Itoa(at)] = searchAsOfNearestQuery(versions, meaningEveryProject, 0, read)
		texts["nearest-one-"+strconv.Itoa(at)] = searchAsOfNearestQuery(versions, meaningOneProject, 0, read)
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
