package serverlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
)

func TestTheFormOfALineLeavesNoPartOfACredential(t *testing.T) {
	t.Parallel()
	type held struct{ Text string }
	places := map[string]func(l *slog.Logger, text string){
		"the message":       func(l *slog.Logger, text string) { l.Info(text) },
		"a text":            func(l *slog.Logger, text string) { l.Info("refused", "said", text) },
		"an error":          func(l *slog.Logger, text string) { l.Info("refused", "error", errors.New(text)) },
		"a list of texts":   func(l *slog.Logger, text string) { l.Info("refused", "topics", []string{"first", text}) },
		"a value of a type": func(l *slog.Logger, text string) { l.Info("refused", "held", held{Text: text}) },
	}
	planteds := append(credentialformtest.Planteds(t), credentialformtest.Planted{
		Name: "a Slack cookie that holds an address", Text: "xo" + "xd-" + "NotASecret/AB1/NotA+Secret==",
	})
	for place, log := range places {
		for _, before := range []string{"", "ACME-1/", "dispatch.document.ACME."} {
			for _, planted := range planteds {
				got := lineOf(t, log, "asked "+before+planted.Text+" and was refused")
				want := lineOf(t, log, "asked "+before+credentialform.Mark+" and was refused")
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s with %q before %s: the line holds %v\nwant %v, as for a credential that was masked before", place, before, planted.Name, got, want)
				}
			}
		}
	}
}

func lineOf(t *testing.T, log func(l *slog.Logger, text string), text string) map[string]any {
	t.Helper()
	var output bytes.Buffer
	log(slog.New(NewHandler(&output)), text)
	var line map[string]any
	if err := json.Unmarshal(output.Bytes(), &line); err != nil {
		t.Fatalf("read the line %q: %v", output.String(), err)
	}
	delete(line, "time")
	return line
}
