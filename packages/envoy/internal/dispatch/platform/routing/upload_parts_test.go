package routing

import (
	"mime/multipart"
	"slices"
	"testing"
)

func TestAnUploadsUndeclaredPartsAreNamedInOrder(t *testing.T) {
	declared := map[string]struct{}{"name": {}, "summary": {}}
	for _, test := range []struct {
		name          string
		fields, files []string
		want          []string
	}{
		{name: "nothing but what the route declares", fields: []string{"name", "summary"}, files: []string{"file"}},
		{name: "the field that marks a file picker", fields: []string{"upload_source"}, files: []string{"file"}},
		{name: "an empty form"},
		{name: "fields of no member", fields: []string{"title", "name", "colour"}, files: []string{"file"}, want: []string{"colour", "title"}},
		{name: "a file under another name", files: []string{"file", "picture"}, want: []string{"picture"}},
		{name: "a member sent as a file", files: []string{"file", "name"}, want: []string{"name"}},
		{name: "the file's name on a field", fields: []string{"file"}, want: []string{"file"}},
		{name: "a field and a file", fields: []string{"title"}, files: []string{"picture"}, want: []string{"picture", "title"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			form := &multipart.Form{Value: map[string][]string{}, File: map[string][]*multipart.FileHeader{}}
			for _, name := range test.fields {
				form.Value[name] = []string{"sent"}
			}
			for _, name := range test.files {
				form.File[name] = []*multipart.FileHeader{{Filename: "sent.txt"}}
			}
			if got := UndeclaredParts(form, declared); !slices.Equal(got, test.want) {
				t.Fatalf("UndeclaredParts = %q, want %q", got, test.want)
			}
		})
	}
}
