package api // want `^errortext: the allow list names refusePriorityWrite's refusal of code RankInput in api/priorities\.go, and no refusal there carries error text: remove the entry$`

import (
	"errors"
	"log/slog"
	"strings"
)

type ref struct{ name string }

// parseRef answers the refusal errorf builds for a value that is no reference, as
// parseRequestRef does: its caller writes that refusal, or drops it.
func parseRef(raw string) (ref, error) {
	if !strings.HasPrefix(raw, "dispatch://") {
		return ref{}, errorf(code, "%q is no reference", raw)
	}
	return ref{raw}, nil
}

// descriptionRefs leaves out each value parseRef refuses, as descriptionReferences does: it
// drops that refusal, so a call to it answers no refusal.
func descriptionRefs(description string) ([]string, error) {
	if strings.ContainsRune(description, 0) {
		return nil, errors.New("the description holds a NUL")
	}
	var refs []string
	for rest := description; rest != ""; {
		var raw string
		raw, rest, _ = strings.Cut(rest, " ")
		if _, err := parseRef(raw); err != nil {
			continue
		}
		refs = append(refs, raw)
	}
	return refs, nil
}

func listPriorities(descriptions []string) [][]string {
	cited := make([][]string, len(descriptions))
	for index, description := range descriptions {
		refs, err := descriptionRefs(description)
		if err != nil {
			slog.Warn("dispatch: no reference of a description it could not read", "error", err) // allowed: descriptionRefs answers no refusal
			continue
		}
		cited[index] = refs
	}
	return cited
}

// checkPriorities answers the refusal parseRef builds, so a log beside that call is the log of a
// refusal its caller writes.
func checkPriorities(descriptions []string) error {
	for _, description := range descriptions {
		if _, err := descriptionRefs(description); err != nil {
			slog.Warn("dispatch: a description it could not read", "error", err) // want `error text in a refusal log`
			continue
		}
		if _, err := parseRef(description); err != nil {
			return err
		}
	}
	return nil
}
