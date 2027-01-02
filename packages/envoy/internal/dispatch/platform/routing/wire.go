package routing

import (
	"encoding/json"
	"log/slog"
	"mime/multipart"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

const UploadFilePart = "file"

type UploadFile struct {
	Name        string
	ContentType string
	Content     []byte
	FilePicker  bool
}

// UndeclaredParts is the names of the fields and the files of an upload's form that its route does
// not declare, sorted. declared is the members of the type of the route's body. The layer that
// refuses an undeclared field reads no form itself, so whoever reads one gives it these names.
func UndeclaredParts(form *multipart.Form, declared map[string]struct{}) []string {
	var undeclared []string
	for name := range form.Value {
		if _, ok := declared[name]; !ok && name != contracts.DispatchUploadSourceField {
			undeclared = append(undeclared, name)
		}
	}
	for name := range form.File {
		if name != UploadFilePart {
			undeclared = append(undeclared, name)
		}
	}
	slices.Sort(undeclared)
	return undeclared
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
