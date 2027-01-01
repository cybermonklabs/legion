package changeplan

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	copiedOption = "copied:option"
	copiedRest   = "copied:rest"
	copiedWhole  = "copied:whole:"
)

func (f *filler) copiedOut(fields []field) ([]field, map[string]bool) {
	copied := f.operation.Copied
	if !copied.Made() {
		return fields, nil
	}
	held := map[string]bool{}
	kept := slices.DeleteFunc(fields, func(field field) bool {
		_, member := copied.Members[field.name]
		taken := !field.query && (member || field.name == copied.Options)
		if taken {
			held[field.name] = true
		}
		return taken
	})
	return kept, held
}

func (f *filler) copyRecord(held map[string]bool, fields []field, found answers) error {
	copied := f.operation.Copied
	read, named := f.catalogue.Named(copied.Read)
	if !copied.Made() || !named {
		return nil
	}
	at, err := goingapi.Path(read.Pattern, f.escapedPath())
	if err != nil {
		return err
	}
	var raw json.RawMessage
	readable := false
	if err := reading(f.ctx, f.writes, question.ReadLabel(f.catalogue, at, f.shownOr(lastPlaceholder(read.Pattern), "")), func() (string, error) {
		var err error
		raw, readable, err = f.source.Read(f.ctx, at, nil)
		return "", err
	}); err != nil {
		return err
	}
	name := lastPlaceholder(read.Pattern)
	var record map[string]any
	if !readable || json.Unmarshal(raw, &record) != nil {
		return ask("I could not read %s. Which one do you mean?", f.shownOr(name, "it"))
	}
	for _, member := range slices.Sorted(maps.Keys(copied.Members)) {
		if held[member] {
			values := dotted(record, copied.Members[member])
			if len(values) == 0 {
				f.body[member] = nil
			} else {
				f.body[member] = values[0]
			}
		}
	}
	rest := slices.IndexFunc(fields, func(field field) bool { return !field.query && field.name == copied.Rest })
	var labels []string
	if held[copied.Options] {
		for _, value := range dotted(record, copied.Labels) {
			if label, isText := value.(string); isText && label != "" && !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
	}
	about := ""
	if words := f.shownOr(name, ""); words != "" {
		about = " It is made on " + words + "."
	}
	questions := map[string]agentloop.Question{}
	byOption := map[string]string{}
	if len(labels) != 0 {
		options := map[string]string{none: "None of these: `request` chooses none of these options."}
		for number, label := range labels {
			key := fmt.Sprintf("option:%d", number+1)
			byOption[key], options[key] = label, fmt.Sprintf("Option %d of %d: “%s”.", number+1, len(labels), label)
			if first, after, long := optionParts(label); long && rest >= 0 {
				questions[fmt.Sprintf("%s%d", copiedWhole, number+1)] = noul("%sThe assistant is to make this call: %s%s Its option %d is “%s”. "+
					"Does `request` say all of it, in its words or in what they mean, and not only its first word “%s”: does it also say “%s”? "+
					"Answer no when `request` gives only “%s”, or terms of its own in place of “%s”.",
					askedOn, summary(f.operation), about, number+1, label, first, after, first, after)
			}
		}
		questions[copiedOption] = choice(options, "%sThe assistant is to make this call: %s%s Its options, in the order the ask lists them, are %s. "+
			"Which of them does `request` choose for its member `%s`? Words that name an option loosely choose it: by its place (\"the second one\"), "+
			"by its first words (\"yes\" for an option that starts with “Yes”), or by what it means.",
			askedOn, summary(f.operation), about, quotedAll(labels), copied.Options)
	}
	if rest >= 0 && len(labels) != 0 {
		questions[copiedRest] = noul("%sThe assistant is to make this call: %s%s Besides choosing one of the options %s, does `request` give words of its own for its member `%s`, "+
			"such as a condition, a time, a name or a reason? Answer no when the words only choose an option.", askedOn, summary(f.operation), about, quotedAll(labels), copied.Rest)
	}
	got, err := f.decide(questions)
	if err != nil {
		return err
	}
	label := ""
	picked := got.pick(copiedOption)
	if value, chosen := byOption[picked]; chosen && chosenLikelihood(got[copiedOption]) > likely && !ownInPlace(got, picked) {
		label = value
		f.body[copied.Options] = []any{label}
	}
	if rest < 0 {
		return nil
	}
	if label == "" {
		fields[rest].required = true
	}
	if label == "" || got.yes(copiedRest) {
		found["touch:"+copied.Rest] = agentloop.Decision{Noul: 1}
	}
	return nil
}

func ownInPlace(got answers, option string) bool {
	whole, asked := got[copiedWhole+strings.TrimPrefix(option, "option:")]
	return asked && got[copiedRest].Noul > clearly && whole.Noul <= likely
}

func optionParts(label string) (first, after string, long bool) {
	words := strings.Fields(label)
	if len(words) < 2 {
		return "", "", false
	}
	return strings.Trim(words[0], ",.;:"), strings.Trim(strings.TrimSpace(label)[len(words[0]):], " ,.;:"), true
}

func quotedAll(labels []string) string {
	quoted := make([]string, len(labels))
	for at, label := range labels {
		quoted[at] = "“" + label + "”"
	}
	return strings.Join(quoted, ", ")
}

func dotted(value any, path string) []any {
	if path == "" {
		return []any{value}
	}
	head, tail, _ := strings.Cut(path, ".")
	switch typed := value.(type) {
	case map[string]any:
		member, held := typed[head]
		if !held || member == nil {
			return nil
		}
		return dotted(member, tail)
	case []any:
		var all []any
		for _, item := range typed {
			all = append(all, dotted(item, path)...)
		}
		return all
	}
	return nil
}
