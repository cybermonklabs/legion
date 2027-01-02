package artifactcmd

import (
	"bytes"
	"encoding/json"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
)

const (
	source  = "Dispatch API"
	noInput = "None. The command does not read stdin."
	refHelp = "The document: KEY/spec, KEY/plan, KEY/artifact/SLUG, PROJECT/artifact/SLUG, a dispatch:// address, " +
		"a Dispatch link, or a whole artifact id. SLUG may also be the document's name."
	writeAuthority = "Acts for the calling session, or for the signed-in person outside a session."
)

var refArgument = clikit.Argument{Name: "REF", Binding: "artifact", Required: true, Description: refHelp}

func ownerOf(t docref.Target) subscribe.Owner {
	if t.Issue != "" {
		return subscribe.IssueTopic(t.Issue)
	}
	return subscribe.DocumentTopic(t.Project, t.Slug)
}

func documentNames(t docref.Target, name, slug string) string {
	return name + " (" + slug + ") of " + ownerOf(t).Label
}

type field struct {
	name  string
	value any
}

func ownerFields(t docref.Target, fields ...field) []field {
	if t.Issue != "" {
		return append([]field{{"issue", t.Issue}}, fields...)
	}
	return append([]field{{"project", t.Project}, {"artifact", t.ID}, {"document", ownerOf(t).Label}}, fields...)
}

func object(fields ...field) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{")
	seen := map[string]bool{}
	for _, f := range fields {
		if f.value == nil || seen[f.name] {
			continue
		}
		seen[f.name] = true
		name, err := encode(f.name)
		if err != nil {
			return nil, err
		}
		value, err := encode(f.value)
		if err != nil {
			return nil, err
		}
		if b.Len() > 1 {
			b.WriteString(",")
		}
		b.Write(name)
		b.WriteString(":")
		b.Write(value)
	}
	b.WriteString("}")
	return b.Bytes(), nil
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, clikit.Failure(clikit.Problem{Code: "INVALID_OUTPUT", Detail: err.Error()})
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func dryRun(x dispatchcli.Exec, fields ...field) error {
	body, err := object(fields...)
	if err != nil {
		return err
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, body, "", "  "); err != nil {
		return clikit.Failure(clikit.Problem{Code: "INVALID_OUTPUT", Detail: err.Error()})
	}
	return x.Print(clikit.Composite, indented.Bytes(), indented.String())
}

func flagString(x dispatchcli.Exec, name string) (string, bool) {
	f := x.Command().Flags().Lookup(name)
	if f == nil || !f.Changed {
		return "", false
	}
	return f.Value.String(), true
}

func fakeExamples(commands ...string) []clikit.Example {
	examples := make([]clikit.Example, 0, len(commands))
	for _, command := range commands {
		examples = append(examples, clikit.Example{Command: command, Class: "fake"})
	}
	return examples
}
