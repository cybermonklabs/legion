package ghrename

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type Rename struct{ Former, Current string }

type Renames struct {
	pairs   []Rename
	former  map[string]renamed
	current map[string]string
}

type renamed struct {
	formerPrefix string
	pair         Rename
}

func Parse(value string) (Renames, error) {
	if strings.TrimSpace(value) == "" {
		return Renames{}, nil
	}

	type entry struct {
		index        int
		text         string
		pair         Rename
		formerPrefix string
		former       string
		current      string
	}

	var accepted []entry
	for index, text := range strings.Split(value, ",") {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		formerName, currentName, split := strings.Cut(text, "=")
		if !split || strings.Contains(currentName, "=") {
			return Renames{}, fmt.Errorf("rename %d (%q) is no `<former owner>/<name>=<current owner>/<name>`: one = separates the former repository from the current one", index, text)
		}
		formerName, currentName = strings.TrimSpace(formerName), strings.TrimSpace(currentName)
		formerPrefix, ok := repositoryPrefix(formerName)
		if !ok {
			return Renames{}, fmt.Errorf("rename %d names %q as the former repository, which is no `<owner>/<name>`: an owner and a name, both non-empty, parted by one /", index, formerName)
		}
		currentPrefix, ok := repositoryPrefix(currentName)
		if !ok {
			return Renames{}, fmt.Errorf("rename %d names %q as the current repository, which is no `<owner>/<name>`: an owner and a name, both non-empty, parted by one /", index, currentName)
		}
		current := entry{
			index:        index,
			text:         text,
			pair:         Rename{Former: formerName, Current: currentName},
			formerPrefix: formerPrefix,
			former:       strings.ToLower(formerPrefix),
			current:      strings.ToLower(currentPrefix),
		}
		if current.former == current.current {
			return Renames{}, fmt.Errorf("rename %d (%q) names one repository, %s, as its former and its current name: the two sides are two repositories, compared without case", index, text, currentName)
		}
		for _, earlier := range accepted {
			switch {
			case current.former == earlier.former:
				return Renames{}, fmt.Errorf("rename %d (%q) and rename %d (%q) both name %s as the former repository: a repository is renamed from one name", index, text, earlier.index, earlier.text, formerName)
			case current.current == earlier.current:
				return Renames{}, fmt.Errorf("rename %d (%q) and rename %d (%q) both name %s as the current repository: a repository is renamed to one name", index, text, earlier.index, earlier.text, currentName)
			case current.former == earlier.current:
				return Renames{}, fmt.Errorf("rename %d (%q) chains onto rename %d (%q) through %s, the former repository of the one and the current repository of the other: a rename pairs two names, never a chain of three", index, text, earlier.index, earlier.text, formerName)
			case current.current == earlier.former:
				return Renames{}, fmt.Errorf("rename %d (%q) chains onto rename %d (%q) through %s, the current repository of the one and the former repository of the other: a rename pairs two names, never a chain of three", index, text, earlier.index, earlier.text, currentName)
			}
		}
		accepted = append(accepted, current)
	}
	if len(accepted) == 0 {
		return Renames{}, nil
	}

	renames := Renames{
		pairs:   make([]Rename, 0, len(accepted)),
		former:  make(map[string]renamed, len(accepted)),
		current: make(map[string]string, len(accepted)),
	}
	for _, kept := range accepted {
		renames.pairs = append(renames.pairs, kept.pair)
		renames.former[kept.current] = renamed{formerPrefix: kept.formerPrefix, pair: kept.pair}
		canonical, _ := repositoryPrefix(kept.pair.Current)
		renames.current[strings.ToLower(kept.formerPrefix)] = canonical
	}
	return renames, nil
}

func (r Renames) rewrite(subject string) (former string, pair Rename, named bool) {
	if r.former == nil {
		return "", Rename{}, false
	}
	end := repositoryPrefixEnd(subject)
	if end < 0 {
		return "", Rename{}, false
	}
	renamed, found := r.former[strings.ToLower(subject[:end])]
	if !found {
		return "", Rename{}, false
	}
	return renamed.formerPrefix + subject[end:], renamed.pair, true
}

func (r Renames) FormerTopic(subject string) string {
	former, _, _ := r.rewrite(subject)
	if len(former) > contracts.SubjectMaxBytes {
		return ""
	}
	return former
}

func (r Renames) CanonicalTopic(subject string) string {
	if r.current != nil {
		if end := repositoryPrefixEnd(subject); end >= 0 {
			if canonical := r.current[strings.ToLower(subject[:end])]; canonical != "" {
				return canonical + subject[end:]
			}
		}
	}
	return subject
}

func (r Renames) IsZero() bool { return len(r.pairs) == 0 }

func (r Renames) Pairs() []Rename { return slices.Clone(r.pairs) }

func (r Renames) String() string {
	spelled := make([]string, 0, len(r.pairs))
	for _, pair := range r.pairs {
		prefix, _ := repositoryPrefix(pair.Former)
		spelled = append(spelled, pair.Former+"="+pair.Current+" copies to "+prefix)
	}
	return strings.Join(spelled, ", ")
}

func repositoryPrefix(name string) (string, bool) {
	owner, repository, found := strings.Cut(name, "/")
	if !found || owner == "" || repository == "" || strings.Contains(repository, "/") {
		return "", false
	}
	return contracts.GithubRepositoryPrefix(owner, repository), true
}

func repositoryPrefixEnd(subject string) int {
	if !strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		return -1
	}
	owner := strings.IndexByte(subject[len(contracts.GithubTopicPrefix):], '.')
	if owner < 0 {
		return -1
	}
	rest := len(contracts.GithubTopicPrefix) + owner + 1
	name := strings.IndexByte(subject[rest:], '.')
	if name < 0 || rest+name == len(subject)-1 {
		return -1
	}
	return rest + name
}
