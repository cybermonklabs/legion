package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

type workspaceStatusOption struct {
	value string
}

type eventMetadata struct {
	unposted        []string
	deleted         []string
	optionsErr      error
	workspaceStatus workspaceStatusOption
}

// The build-event protocol posts every announced child, as an aborted event where it did not
// happen. Unreadable canonical options do not make the stream's known failed targets disappear.
func readEventMetadata(p string) (eventMetadata, error) {
	var metadata eventMetadata
	f, err := os.Open(p)
	if err != nil {
		return metadata, err
	}
	defer f.Close()
	posted := map[string]bool{}
	var announced []string
	foundCanonical := false
	in := bufio.NewReader(f)
	for n := 0; ; n++ {
		line, err := in.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e struct {
				ID       json.RawMessage   `json:"id"`
				Children []json.RawMessage `json:"children"`
				Line     *struct {
					Label    string `json:"commandLineLabel"`
					Sections []struct {
						Label   string `json:"sectionLabel"`
						Options struct {
							Option []struct {
								Name  string `json:"optionName"`
								Value string `json:"optionValue"`
							} `json:"option"`
						} `json:"optionList"`
					} `json:"sections"`
				} `json:"structuredCommandLine"`
				Aborted *struct {
					Reason string `json:"reason"`
				} `json:"aborted"`
			}
			if jerr := json.Unmarshal(line, &e); jerr != nil {
				var typeErr *json.UnmarshalTypeError
				if !errors.As(jerr, &typeErr) || !(strings.HasPrefix(typeErr.Field, "structuredCommandLine") || strings.HasPrefix(typeErr.Field, "aborted")) {
					return metadata, fmt.Errorf("event %d: %w", n, jerr)
				}
				if metadata.optionsErr == nil {
					metadata.optionsErr = jerr
				}
			}
			id, jerr := canonicalID(e.ID)
			if jerr != nil {
				return metadata, fmt.Errorf("event %d: %w", n, jerr)
			}
			posted[id] = true
			for _, c := range e.Children {
				child, jerr := canonicalID(c)
				if jerr != nil {
					return metadata, fmt.Errorf("event %d: a child: %w", n, jerr)
				}
				announced = append(announced, child)
			}
			switch {
			case metadata.optionsErr != nil:
			case e.Aborted != nil && e.Aborted.Reason != "SKIPPED":
				metadata.optionsErr = fmt.Errorf("a build event was aborted (%s)", e.Aborted.Reason)
			case e.Line != nil && e.Line.Label == "canonical":
				if foundCanonical {
					metadata.optionsErr = errors.New("the build events hold a second canonical command line")
					break
				}
				foundCanonical = true
				for _, section := range e.Line.Sections {
					if section.Label != "command options" {
						continue
					}
					for _, option := range section.Options.Option {
						switch option.Name {
						case "workspace_status_command":
							metadata.workspaceStatus = workspaceStatusOption{value: option.Value}
						case "deleted_packages":
							for _, pkg := range strings.Split(option.Value, ",") {
								if pkg == "" {
									continue
								}
								pkg = mainLabel(pkg)
								if !strings.HasPrefix(pkg, "@") {
									metadata.deleted = append(metadata.deleted, strings.TrimPrefix(pkg, "//"))
								}
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return metadata, err
		}
	}
	for _, a := range announced {
		if !posted[a] {
			metadata.unposted = append(metadata.unposted, a)
			posted[a] = true
		}
	}
	if metadata.optionsErr == nil && !foundCanonical {
		metadata.optionsErr = errors.New("the build events hold no canonical command line")
	}
	if metadata.optionsErr != nil {
		metadata.deleted = nil
	}
	return metadata, nil
}

// canonicalID writes an event's id as JSON with its keys sorted, so a child and the event that
// posts it compare equal whatever order each writes its keys in.
func canonicalID(raw json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	data, err := json.Marshal(v)
	return string(data), err
}
