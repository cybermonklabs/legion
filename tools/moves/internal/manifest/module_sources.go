package manifest

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/module"
)

type ModuleVersion struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}

type ReplacementSources struct {
	Old      ModuleVersion      `json:"old"`
	Owner    string             `json:"owner"`
	Replicas []string           `json:"replicas,omitempty"`
	Stale    []StaleReplacement `json:"stale,omitempty"`
}

type StaleReplacement struct {
	Source string        `json:"source"`
	Target ModuleVersion `json:"target"`
}

func (v *ModuleVersion) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if len(fields) != 2 || fields["path"] == nil || fields["version"] == nil {
		return fmt.Errorf("a replacement module requires exactly path and version")
	}
	type plain ModuleVersion
	return json.Unmarshal(data, (*plain)(v))
}

func (p *ReplacementSources) UnmarshalJSON(data []byte) error {
	type plain ReplacementSources
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key := range fields {
		if key != "old" && key != "owner" && key != "replicas" && key != "stale" {
			return fmt.Errorf("unknown replacement source field %q", key)
		}
	}
	return json.Unmarshal(data, (*plain)(p))
}

func (s *StaleReplacement) UnmarshalJSON(data []byte) error {
	type plain StaleReplacement
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key := range fields {
		if key != "source" && key != "target" {
			return fmt.Errorf("unknown stale replacement field %q", key)
		}
	}
	return json.Unmarshal(data, (*plain)(s))
}

func validateReplacementSources(m Manifest, fields map[string]json.RawMessage) error {
	if _, present := fields["replacement_sources"]; !present {
		return nil
	}
	if m.Kind != ModuleMerge || len(m.ReplacementSources) == 0 {
		return fmt.Errorf("replacement_sources requires module_merge and at least one policy")
	}
	paths := map[string]bool{}
	for _, policy := range m.ReplacementSources {
		if err := module.CheckImportPath(policy.Old.Path); err != nil {
			return fmt.Errorf("replacement_sources old: %w", err)
		}
		if policy.Old.Version != "" {
			if err := module.Check(policy.Old.Path, policy.Old.Version); err != nil {
				return fmt.Errorf("replacement_sources old: %w", err)
			}
		}
		if paths[policy.Old.Path] {
			return fmt.Errorf("replacement_sources repeats logical path %s", policy.Old.Path)
		}
		paths[policy.Old.Path] = true
		sources := map[string]bool{}
		check := func(source string) error {
			if err := CheckPath(source); err != nil {
				return err
			}
			if path.Base(source) != "go.mod" || !slices.Contains(m.Sources, path.Dir(source)) {
				return fmt.Errorf("%s is not a folded source's go.mod", source)
			}
			if sources[source] {
				return fmt.Errorf("source %s is repeated", source)
			}
			sources[source] = true
			return nil
		}
		if err := check(policy.Owner); err != nil {
			return fmt.Errorf("replacement_sources owner: %w", err)
		}
		for _, source := range policy.Replicas {
			if err := check(source); err != nil {
				return fmt.Errorf("replacement_sources replica: %w", err)
			}
		}
		for _, stale := range policy.Stale {
			if err := check(stale.Source); err != nil {
				return fmt.Errorf("replacement_sources stale: %w", err)
			}
			if stale.Target.Version == "" {
				return fmt.Errorf("replacement_sources stale target requires a remote version")
			}
			if err := module.Check(stale.Target.Path, stale.Target.Version); err != nil {
				return fmt.Errorf("replacement_sources stale target: %w", err)
			}
		}
		for _, literal := range m.Replace {
			old, _, _ := strings.Cut(literal, "=")
			old, _, _ = strings.Cut(old, "@")
			if old == policy.Old.Path {
				return fmt.Errorf("replacement_sources and replace both name %s", old)
			}
		}
	}
	return nil
}
