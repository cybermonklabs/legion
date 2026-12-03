package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
)

// The census (testdata/issue-reads/census.sql, run by census.sh over production's database) is
// one JSON object per line, each naming its part: an issue's counts (part issue), what a document
// reference or an artifact id resolves to (part artifact), a page of a project's or a session's
// members (parts project and session), the bytes to seed, and the largest issue of each of R1's
// dimensions (part largest_total). testdata/issue-reads/census-sample.jsonl is a census of
// placeholders in the same form. The run reads only what it needs of each line: whether each
// target exists, and what each artifact is (its id, kind, slug, filename and owner).

// censusLine is one census line, holding the members of every part this package reads.
type censusLine struct {
	Part    string           `json:"part"`
	Key     string           `json:"key"`
	Found   *bool            `json:"found"`
	Project string           `json:"project"`
	Session string           `json:"session"`
	Members []censusArtifact `json:"members"`
	Target  *censusTarget    `json:"target"`
	By      string           `json:"resolved_by"`
	Miss    *string          `json:"miss"`
	Row     *censusArtifact  `json:"artifact"`
	Reads   []struct {
		Number int  `json:"number"`
		Exists bool `json:"exists"`
	} `json:"version_reads"`
	Error string `json:"error"`
}

// censusTarget is what a part artifact line was asked: an owner and a reference as a line spelled
// it, or an artifact id, with the version numbers the lines read.
type censusTarget struct {
	OwnerKind string `json:"owner_kind"`
	Owner     string `json:"owner"`
	Ref       string `json:"ref"`
	ID        string `json:"id"`
}

// censusArtifact is what the census says of one artifact: a part artifact line's, or a member of
// a project's or a session's page. A session's member names no owner: the session is its owner.
type censusArtifact struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Slug      string `json:"slug"`
	Filename  string `json:"filename"`
	OwnerKind string `json:"owner_kind"`
	Owner     string `json:"owner_key"`
}

// ownerRef is a document reference as a line spells it: its owner's kind (issue, project or
// session), the owner's key or id, and the slug or filename, decoded.
type ownerRef struct {
	ownerKind, owner, ref string
}

// censusAnswer is what the census answered for one reference or id: the artifact it resolves to
// and by what (slug, filename or id), or the miss it is, and which of the version numbers asked
// for exist.
type censusAnswer struct {
	id       string
	by       string
	miss     string
	versions map[int]bool
}

// largestDimensions are R1's six dimensions of an issue (plan P2), as part largest_total names
// them: the cohort takes the largest issue of each.
var largestDimensions = []string{"documents", "versions", "comments", "asks", "children", "backlinks"}

// issueCensus is a census read into what the run asks of it.
type issueCensus struct {
	// issues, projects and sessions are the census's answer for each: found or not. A session
	// the census paged is held.
	issues, projects, sessions map[string]bool
	refs                       map[ownerRef]censusAnswer
	ids                        map[string]censusAnswer
	// artifacts is every artifact the census describes, by id; bySlug and byFilename find one
	// by its owner and its slug or its filename, as the server's own lookups do.
	artifacts          map[string]censusArtifact
	bySlug, byFilename map[ownerRef]string
	// largest is each dimension's issues, largest first (part largest_total).
	largest map[string][]string
	// readVersions is, for each artifact a line resolved, every version number any line of it
	// asked for and whether it exists: a version is the artifact's, whichever line read it.
	readVersions map[string]map[int]bool
	// failed counts the census's error lines: batches whose targets it did not answer.
	failed int
}

func newIssueCensus() *issueCensus {
	return &issueCensus{
		issues: map[string]bool{}, projects: map[string]bool{}, sessions: map[string]bool{},
		refs: map[ownerRef]censusAnswer{}, ids: map[string]censusAnswer{},
		artifacts: map[string]censusArtifact{}, bySlug: map[ownerRef]string{}, byFilename: map[ownerRef]string{},
		largest: map[string][]string{}, readVersions: map[string]map[int]bool{},
	}
}

// readIssueCensus reads a census file, one JSON object a line.
func readIssueCensus(path string) (*issueCensus, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c := newIssueCensus()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<30)
	for n := 1; sc.Scan(); n++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		if err := c.add([]byte(text)); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// add reads one census line.
func (c *issueCensus) add(raw []byte) error {
	var line censusLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return err
	}
	if line.Error != "" {
		c.failed++
		return nil
	}
	switch line.Part {
	case "issue":
		c.issues[line.Key] = line.Found != nil && *line.Found
	case "project":
		c.projects[line.Project] = c.projects[line.Project] || (line.Found != nil && *line.Found)
		for _, m := range line.Members {
			c.know(m)
		}
	case "session":
		c.sessions[line.Session] = true
		for _, m := range line.Members {
			m.OwnerKind, m.Owner = "session", line.Session
			c.know(m)
		}
	case "artifact":
		if line.Target == nil {
			return fmt.Errorf("a part artifact line with no target")
		}
		answer := censusAnswer{by: line.By, versions: map[int]bool{}}
		switch {
		case line.Row != nil:
			answer.id = line.Row.ID
			c.know(*line.Row)
		case line.Miss != nil:
			answer.miss = *line.Miss
		default:
			return fmt.Errorf("a part artifact line that names neither an artifact nor a miss")
		}
		for _, r := range line.Reads {
			answer.versions[r.Number] = r.Exists
		}
		if answer.id != "" {
			read := c.readVersions[answer.id]
			if read == nil {
				read = map[int]bool{}
				c.readVersions[answer.id] = read
			}
			for number, exists := range answer.versions {
				read[number] = read[number] || exists
			}
		}
		// A target two census files name (a later census reading versions written after the
		// first) keeps every version each file read, and the artifact the first resolved it to.
		held, ok := c.refs[ownerRef{line.Target.OwnerKind, line.Target.Owner, line.Target.Ref}]
		if t := line.Target; t.ID != "" {
			held, ok = c.ids[t.ID]
		}
		if ok {
			for number, exists := range answer.versions {
				held.versions[number] = held.versions[number] || exists
			}
			if held.id == "" && answer.id != "" {
				held.id, held.miss, held.by = answer.id, "", answer.by
			}
			answer = held
		}
		if t := line.Target; t.ID != "" {
			c.ids[t.ID] = answer
		} else {
			c.refs[ownerRef{t.OwnerKind, t.Owner, t.Ref}] = answer
		}
	case "largest_total":
		var dims map[string]json.RawMessage
		if err := json.Unmarshal(raw, &dims); err != nil {
			return err
		}
		for _, d := range largestDimensions {
			var ranked []struct {
				Key string `json:"key"`
			}
			if dims[d] == nil {
				continue
			}
			if err := json.Unmarshal(dims[d], &ranked); err != nil {
				return fmt.Errorf("largest_total %s: %w", d, err)
			}
			for _, r := range ranked {
				c.largest[d] = append(c.largest[d], r.Key)
			}
		}
	}
	return nil
}

// idAnswer is the census's answer for the artifact id: the answer of a line that named the id,
// else, for an artifact another line resolved (by its owner and slug, or as a member of a page),
// that artifact, resolved by its id. Either answers every version any line of the artifact read
// (everyRead). An id no line names and no line resolved is not held.
func (c *issueCensus) idAnswer(id string) (censusAnswer, bool) {
	answer, held := c.ids[id]
	if !held {
		if _, known := c.artifacts[id]; !known {
			return censusAnswer{}, false
		}
		answer = censusAnswer{id: id, by: "id"}
	}
	return c.everyRead(answer), true
}

// everyRead is answer with the versions of every line that resolved its artifact: a version
// exists or not whichever line asked for it, so a read by id of a version a reference's line
// asked for, or one a later census asked for, has its answer.
func (c *issueCensus) everyRead(answer censusAnswer) censusAnswer {
	if answer.id == "" || len(c.readVersions[answer.id]) == 0 {
		return answer
	}
	versions := maps.Clone(c.readVersions[answer.id])
	for number, exists := range answer.versions {
		versions[number] = versions[number] || exists
	}
	answer.versions = versions
	return answer
}

// know records what the census says of one artifact.
func (c *issueCensus) know(a censusArtifact) {
	if a.ID == "" {
		return
	}
	c.artifacts[a.ID] = a
	if a.Slug != "" {
		c.bySlug[ownerRef{a.OwnerKind, a.Owner, a.Slug}] = a.ID
	}
	if a.Filename != "" {
		c.byFilename[ownerRef{a.OwnerKind, a.Owner, a.Filename}] = a.ID
	}
}

// artifactOf is the artifact a reference names as the census describes them: its own answer for
// the reference where it resolved one, else the owner's artifact of that slug, else the owner's
// artifact of that filename, a session's among them (a session's file read by its filename is a
// miss, since loadAgentArtifact reads by slug alone, and the filename is still that file's).
// byFilename is whether it matched the filename; ok is false when the census knows no such
// artifact.
func (c *issueCensus) artifactOf(r ownerRef) (id string, byFilename, ok bool) {
	if a, held := c.refs[r]; held && a.id != "" {
		return a.id, a.by == "filename", true
	}
	if id, held := c.bySlug[r]; held {
		return id, false, true
	}
	if id, held := c.byFilename[r]; held {
		return id, true, true
	}
	return "", false, false
}
