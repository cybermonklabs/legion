package api

import "net/http"

type server struct{}

// keepDecision is the Keep of a decision node.
func (s *server) keepDecision(w http.ResponseWriter, r *http.Request) {} // allowed: the Keep stays

// issueDecisionsDocument reads an issue's decisions document, a method (the plant's shape).
func (s *server) issueDecisionsDocument(key string) string { return key } // want `^decisionsdoc: api declares issueDecisionsDocument, the reader of an issue's decisions document, which is retired: an issue's decisions are decision nodes of its spec, which the Decisions read answers; delete it$`

// issueDecisionsDocumentPath names the document's path, a name that is not the reader's.
func issueDecisionsDocumentPath(key string) string { return key + "/decisions.md" } // allowed: another name

// documentReaders holds a function value of the reader's name, which no declaration declares.
var documentReaders = map[string]func(string) string{
	"issueDecisionsDocument": func(key string) string { return key }, // allowed: no function declaration
}
