//go:build testhooks

package search_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestZZTheWordsOfMainAsText(t *testing.T) {
	versions := store.TextVersions{Cut: time.Date(2001, 2, 3, 4, 5, 6, 789012000, time.UTC)}
	for name, text := range map[string]string{
		"ranks-first":       core.SearchAsOfVersionsForTest(versions, true, core.SearchMeaningSeenParamForTest, 0),
		"ranks-first-lists": core.SearchAsOfKeywordLegsForTest(core.SearchAsOfLiteralForTest(versions), true, 0),
		"read-whole":        core.SearchAsOfVersionsForTest(versions, false, core.SearchMeaningSeenParamForTest, 0),
		"read-whole-lists":  core.SearchAsOfKeywordLegsForTest(core.SearchAsOfLiteralForTest(versions), false, 0),
	} {
		var packed bytes.Buffer
		w := gzip.NewWriter(&packed)
		_, _ = w.Write([]byte(text))
		_ = w.Close()
		coded := base64.StdEncoding.EncodeToString(packed.Bytes())
		for at := 0; at < len(coded); at += 900 {
			t.Logf("DUMP %s %05d %s", name, at, coded[at:min(at+900, len(coded))])
		}
		t.Logf("DUMPED %s %d bytes", name, len(text))
	}
	t.Fail()
}
