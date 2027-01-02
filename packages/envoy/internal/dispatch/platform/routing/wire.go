package routing

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// UploadFile is the file of an upload. An input that has one beside its Body takes the body as JSON, and as a
// form that gives each member of the body as a field (FormFieldsOf) and the file as the part file. It is empty
// where the request is JSON or the form has no file.
//
// A member that the file can stand in for is not required, and the handler refuses a request with neither,
// since the type of the body cannot say that. The handler finds each field that was sent, but upload_source, in
// the Chain's Members, so it can refuse one that the body does not declare.
//
// Where Huma reads the request, the server does not start with a body that a form cannot give: one that is
// Sensitive, one whose schema is a oneOf or the like, and one with a member file or upload_source.
type UploadFile struct {
	Name        string
	ContentType string
	Content     []byte
	FilePicker  bool
}

func WriteJSON(w http.ResponseWriter, status int, body any) {
	if writer, ok := w.(JSONWriter); ok {
		writer.WriteJSON(status, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}
