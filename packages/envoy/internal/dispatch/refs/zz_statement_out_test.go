package refs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestZZStatementOut(t *testing.T) {
	t.Parallel()
	out := os.Getenv("ZZ_OUT")
	for name, viewer := range map[string]model.Viewer{
		"all":  {Person: "bob", Open: true, All: true},
		"some": {Person: "bob", Open: true, Sees: []string{"NEAR", "SHAPE"}, AnyPrivate: true},
	} {
		reader := referencedByReader{who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
		query := referencedByQueryFor("NEAR-1", ReferencedByDetails, reader)
		sql, args, err := referencedByCountStatement(query.reading(reader.who), query)
		if err != nil {
			t.Fatal(err)
		}
		for index, arg := range args {
			if raw, ok := arg.([]byte); ok {
				args[index] = map[string]any{"json": json.RawMessage(raw)}
			}
		}
		encoded, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		for file, body := range map[string][]byte{"count.sql": []byte(sql), "args.json": encoded} {
			if err := os.WriteFile(filepath.Join(out, name+"."+file), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
