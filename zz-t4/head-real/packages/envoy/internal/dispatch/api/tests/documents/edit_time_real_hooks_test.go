//go:build !race && testhooks

package documents_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var codedDocumentText = regexp.MustCompile("`[^`]*`")

func (s *editServer) uploadArchived(t *testing.T, shape editShape) editedDocument {
	t.Helper()
	markdown := shape.markdown(t)
	issue := s.issue(t, "The issue of "+measuredDocument, shortSpec)
	response := apitest.IssueDocumentUpload(t, s.handler, issue, measuredDocument, markdown)
	if response.Code == http.StatusCreated {
		fmt.Printf("REAL shape=%s markdown=%d upload=as-itself\n", shape.name, len(markdown))
		return editedDocument{issue: issue, id: apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response).Artifact.ID}
	}
	var answer struct{ Code, Error string }
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	masked := codedDocumentText.ReplaceAllString(quotedDocumentText.ReplaceAllString(answer.Error, `"…"`), "`…`")
	fmt.Printf("REAL shape=%s markdown=%d upload=as-a-small-document status=%d code=%s error=%.240s\n", shape.name, len(markdown), response.Code, answer.Code, masked)
	response = apitest.IssueDocumentUpload(t, s.handler, issue, measuredDocument, "# Measured\n\nThe stored state takes the place of this text.\n")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload the small document: status=%d", response.Code)
	}
	return editedDocument{issue: issue, id: apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact.ID}
}

func holdsParagraphs(kind string) bool {
	return strings.HasPrefix(kind, "table") || strings.HasSuffix(kind, "_list") || kind == "list_item" || kind == "blockquote"
}

func paragraphsUnder(block *pmdoc.Node) []*pmdoc.Node {
	if block.Type == "paragraph" {
		return []*pmdoc.Node{block}
	}
	var found []*pmdoc.Node
	if holdsParagraphs(block.Type) {
		for _, child := range block.Children {
			found = append(found, paragraphsUnder(child)...)
		}
	}
	return found
}

// loosePlaces takes places of a document that was not made for the test: one phrase in a run without marks for each paragraph.
func loosePlaces(t *testing.T, markdown string, tree *pmdoc.Node) []editPlace {
	t.Helper()
	var paragraphs []*pmdoc.Node
	for _, block := range tree.Children {
		paragraphs = append(paragraphs, paragraphsUnder(block)...)
	}
	var places []editPlace
	for _, paragraph := range fromTheMiddle(paragraphs) {
		phrase := ""
		for _, child := range paragraph.Children {
			if phrase == "" && child.Type == "text" && len(child.Marks) == 0 {
				phrase = loosePhrase(markdown, child.Text)
			}
		}
		if phrase == "" || paragraph.ID() == "" {
			continue
		}
		encoded, err := paragraph.TokenJSON()
		if err != nil {
			t.Fatalf("encode a paragraph: %v", err)
		}
		places = append(places, editPlace{block: paragraph.ID(), unlistedToken: fmt.Sprintf("sha256:%x", sha256.Sum256(encoded)), phrase: phrase})
		if len(places) == editPlacesWanted {
			break
		}
	}
	return places
}

func loosePhrase(markdown, text string) string {
	fields := strings.Fields(text)
	for words := 6; words >= 3; words-- {
		for first := 0; first+words <= len(fields); first++ {
			phrase := strings.Join(fields[first:first+words], " ")
			if plainText.MatchString(phrase) && strings.Contains(text, phrase) && strings.Count(markdown, phrase) == 1 {
				return phrase
			}
		}
	}
	return ""
}
