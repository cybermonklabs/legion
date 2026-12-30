package requiredmembers

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"testing"
)

func TestMultipartDeletionRemovesTheFilePartNotItsBytes(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/uploads":{"post":{"requestBody":{"required":true,"content":{"multipart/form-data":{"schema":{"type":"object","required":["file"],"properties":{"file":{"type":"string","format":"binary"}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "seed.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "seed bytes"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Target: "/api/v2/uploads", Type: writer.FormDataContentType(), Body: body.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range forms {
		_, parameters, err := mime.ParseMediaType(form.Sample.Type)
		if err != nil {
			t.Fatal(err)
		}
		read := multipart.NewReader(bytes.NewReader(form.Sample.Body), parameters["boundary"])
		file, err := read.NextPart()
		if err != nil || file.FormName() != "file" || file.FileName() != "seed.txt" {
			t.Fatalf("file part = %v, %v", file, err)
		}
		content, err := io.ReadAll(file)
		if err != nil || string(content) != "seed bytes" {
			t.Fatalf("file bytes = %q, %v", content, err)
		}
		for _, mutation := range form.Mutations {
			if mutation.Kind != Missing || mutation.Pointer != "/body/file" {
				continue
			}
			_, parameters, err := mime.ParseMediaType(mutation.Sample.Type)
			if err != nil {
				t.Fatal(err)
			}
			read := multipart.NewReader(bytes.NewReader(mutation.Sample.Body), parameters["boundary"])
			if part, err := read.NextPart(); err != io.EOF {
				t.Fatalf("deleted file remains: %v (%v)", part, err)
			}
			return
		}
	}
	t.Fatal("no file deletion request was generated")
}
