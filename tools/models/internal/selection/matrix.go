package selection

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// Leg is one matrix leg: a model, or one leg of a model's depth, and the tools and services its
// checks require. ID names the leg; a leg of a depth's legs runs `run Model --leg Leg`.
type Leg struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Leg      string `json:"leg"`
	Kind     string `json:"kind"`
	Java     bool   `json:"java"`
	Lean     bool   `json:"lean"`
	Fuzz     bool   `json:"fuzz"`
	Postgres bool   `json:"postgres"`
	Bun      bool   `json:"bun"`
}

func Matrix(ctx context.Context, root string, catalog []manifest.Model, o Options, lister *Packages, stderr io.Writer) ([]Leg, error) {
	selected, err := matrixLegs(ctx, root, catalog, o, lister, stderr)
	if err != nil {
		return nil, err
	}
	legs := make([]Leg, 0, len(selected))
	for _, s := range selected {
		legs = append(legs, s.leg)
	}
	return legs, nil
}

// selectedLeg is a matrix leg and the model as the leg runs it: its stages and the properties they
// decide.
type selectedLeg struct {
	leg   Leg
	model Model
}

func matrixLegs(ctx context.Context, root string, catalog []manifest.Model, o Options, lister *Packages, stderr io.Writer) ([]selectedLeg, error) {
	if name, unknown := unknownModel(catalog, o.Models); unknown {
		return nil, &Error{"select: unknown model " + name}
	}
	o.All = len(o.Models) == 0
	selected, err := filterModels(ctx, root, catalog, o, lister, stderr, "select")
	if err != nil {
		return nil, err
	}
	legs := make([]selectedLeg, 0, len(selected))
	for _, m := range selected {
		splits := m.Depths[o.Depth].Legs
		if len(splits) == 0 {
			legs = append(legs, selectedLeg{matrixLeg(m, o.Depth, m.ID, ""), m})
			continue
		}
		// A leg runs its own stages and reports the checks they decide; one that the --stage filter
		// leaves no stage is not selected.
		for _, split := range splits {
			if !slices.ContainsFunc(split.Stages, func(stage string) bool { return slices.Contains(m.Stages, stage) }) {
				continue
			}
			leg := m
			leg.Stages = split.Stages
			leg.Properties = slices.DeleteFunc(slices.Clone(m.Properties), func(p manifest.Property) bool { return !decidedIn(p, split.Stages) })
			legs = append(legs, selectedLeg{matrixLeg(leg, o.Depth, m.ID+"/"+split.Name, split.Name), leg})
		}
	}
	return legs, nil
}

// matrixLeg is the leg that runs m's selected stages and properties.
func matrixLeg(m Model, depth, id, name string) Leg {
	profile := m.Depths[depth]
	leg := Leg{ID: id, Model: m.ID, Leg: name, Kind: m.Kind, Java: m.NeedsJava(depth), Lean: m.Kind == "lean"}
	for _, test := range m.GoTests {
		if !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
			continue
		}
		fuzz := FuzzApplies(test, profile.Fuzz) && slices.Contains(m.Stages, "fuzz")
		leg.Fuzz = leg.Fuzz || fuzz
		leg.Postgres = leg.Postgres || test.Postgres && (fuzz || slices.Contains(m.Stages, "go-tests"))
	}
	// The manifest permits families only at deep. The leg needs Bun only if it runs them.
	leg.Bun = m.usesPinnedBun && m.RunsFamilies(depth)
	return leg
}

// FuzzApplies reports whether the selected depth enables a test's fuzz target.
func FuzzApplies(test manifest.GoTest, duration string) bool {
	return test.Fuzz != "" && duration != ""
}

const FamilyCIRoute = "ci.yaml's formal-models-deep job (daily on main, and gh workflow run ci.yaml -f job=formal-models-deep), at the depth deep"

// The routes of a leg of the deep run (select --lists).
const (
	// RouteRunner runs the leg on the runner it landed on, at the --jobs of its Jobs.
	RouteRunner = "runner"
	// RouteUnfit fails a leg that does not fit the runner it landed on at the --jobs the fit rule
	// gives it on manifest.HostedRunner, or that fits HostedRunner at no --jobs.
	RouteUnfit = "unfit"
	// RouteJob fails a leg that needs PostgreSQL or Bun, which the deep job does not install.
	RouteJob = "job"
	// RouteNone is the one leg of a selection with no leg: GitHub fails a matrix with no row.
	RouteNone = "none"
)

// ListLeg is one leg of the deep run's matrix: where it runs, and each check it decides.
type ListLeg struct {
	ID         string      `json:"id"`
	Model      string      `json:"model"`
	Leg        string      `json:"leg"`
	Route      string      `json:"route"`
	Jobs       int         `json:"jobs"`
	Java       bool        `json:"java"`
	Lean       bool        `json:"lean"`
	Properties []DeepCheck `json:"properties"`
	Reason     string      `json:"reason"`
}

// DeepCheck is a property a deep leg decides, and its check in .dispatch/spec/models.yaml.
type DeepCheck struct {
	Name  string `json:"name"`
	Check string `json:"check"`
}

// Lists is the matrix of ci.yaml's formal-models-deep job. Each selected deep leg gets the --jobs
// the fit rule gives it on manifest.HostedRunner, the figure models validate checked, and runs
// where runner, the machine it landed on, fits it at that --jobs; runner nil is HostedRunner's
// reading alone. A selection with no leg gives one RouteNone leg for every check at deep.
func Lists(ctx context.Context, root string, catalog []manifest.Model, o Options, runner *manifest.Runner, lister *Packages, stderr io.Writer) ([]ListLeg, error) {
	selected, err := matrixLegs(ctx, root, catalog, o, lister, stderr)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return []ListLeg{{ID: RouteNone, Route: RouteNone, Properties: DeepChecks(catalog), Reason: "no leg selected"}}, nil
	}
	lists := make([]ListLeg, 0, len(selected))
	for _, s := range selected {
		l := ListLeg{ID: s.leg.ID, Model: s.leg.Model, Leg: s.leg.Leg, Java: s.leg.Java, Lean: s.leg.Lean,
			Properties: DeepChecks([]manifest.Model{s.model.Model})}
		i := slices.IndexFunc(catalog, func(m manifest.Model) bool { return m.ID == s.leg.Model })
		l.Route, l.Jobs, l.Reason = route(catalog[i], s, runner)
		lists = append(lists, l)
	}
	return lists, nil
}

// route gives a leg's route, its --jobs, and the reason: the fit rule's worst case for a leg that
// runs, and why it does not otherwise. The fit rule reads the model as the manifest holds it, as
// models validate does.
func route(m manifest.Model, s selectedLeg, runner *manifest.Runner) (string, int, string) {
	if s.leg.Postgres || s.leg.Bun {
		return RouteJob, 0, jobReason(s)
	}
	hosted := manifest.Fit(m, "deep", s.leg.Leg, manifest.HostedRunner)
	if !hosted.Fits {
		return RouteUnfit, 0, fmt.Sprintf("fits HostedRunner (%s) at no --jobs: %s", runnerText(manifest.HostedRunner), hosted.Reason)
	}
	var why string
	switch {
	case runner == nil:
	case runner.CPUs < hosted.Jobs:
		why = fmt.Sprintf("it needs %d CPUs", hosted.Jobs)
	default:
		if here := manifest.FitAt(m, "deep", s.leg.Leg, *runner, hosted.Jobs); !here.Fits {
			why = here.Reason
		}
	}
	if why == "" {
		return RouteRunner, hosted.Jobs, fmt.Sprintf("the fit rule's worst case at --jobs %d is %g minutes and %g GiB of heaps", hosted.Jobs, hosted.WorstMinutes, hosted.HeapGiB)
	}
	return RouteUnfit, hosted.Jobs, fmt.Sprintf("this runner has %s, and HostedRunner %s; at --jobs %d, the fit rule's figure on HostedRunner, %s; the leg runs at no other --jobs",
		runnerText(*runner), runnerText(manifest.HostedRunner), hosted.Jobs, why)
}

func runnerText(r manifest.Runner) string {
	return fmt.Sprintf("%d CPUs, %d GiB and a %d-minute limit", r.CPUs, r.MemoryGiB, r.LimitMinutes)
}

// jobReason names what a leg needs that the deep job does not install, and the build Job command
// for the part of it that models job runs, where it runs any.
func jobReason(s selectedLeg) string {
	var needs []string
	if s.leg.Postgres {
		needs = append(needs, "PostgreSQL")
	}
	if s.leg.Bun {
		needs = append(needs, "Bun")
	}
	reason := "needs " + strings.Join(needs, " and ") + ", which this job does not install, and no workflow holds a build-namespace credential; "
	m := s.model
	if m.Kind == "quint" && m.Depths["deep"].Exhaustive != nil && slices.Contains(m.Stages, "exhaustive") && !m.RunsFamilies("deep") {
		return reason + "run its exhaustive stage in a build namespace: models job " + m.ID + " --depth deep --stage exhaustive --image '" + buildjob.Image + "'"
	}
	return reason + "models job runs no stage of it, since it runs only the exhaustive stage of a Quint model whose deep depth runs no family"
}

// DeepChecks lists each property that models check at deep, with its check, in manifest order.
func DeepChecks(models []manifest.Model) []DeepCheck {
	checks := []DeepCheck{}
	for _, m := range models {
		for _, p := range m.Properties {
			if p.ChecksAt("deep") {
				checks = append(checks, DeepCheck{Name: p.Name, Check: DeepCheckID(m.ID, p.Name)})
			}
		}
	}
	return checks
}

// positionWord is a word that a Dispatch spec id refuses as a position: digits alone, or one letter
// and digits (specgraph.IsID).
var positionWord = regexp.MustCompile(`^(?:[0-9]+|[a-z][0-9]+)$`)

var digitNames = [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}

// DeepCheckID is the id of a property's check at deep: the model, deep and the property in kebab
// case, with each digit of a position word written as its name, so T1 gives t-one.
func DeepCheckID(model, property string) string {
	var words []string
	for _, word := range append(append(strings.Split(model, "-"), "deep"), kebabWords(property)...) {
		if !positionWord.MatchString(word) {
			words = append(words, word)
			continue
		}
		if word[0] >= 'a' {
			words, word = append(words, word[:1]), word[1:]
		}
		for _, digit := range word {
			words = append(words, digitNames[digit-'0'])
		}
	}
	return strings.Join(words, "-")
}

// kebabWords splits a name at underscores, hyphens and the start of each capitalized word, in
// lower case: swapHeader_fst gives swap, header and fst, and HTTPRequest gives http and request.
func kebabWords(name string) []string {
	var words []string
	var word []rune
	runes := []rune(name)
	for i, r := range runes {
		if r == '_' || r == '-' {
			if len(word) > 0 {
				words, word = append(words, string(word)), nil
			}
			continue
		}
		if unicode.IsUpper(r) && len(word) > 0 {
			previous := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(previous) || unicode.IsDigit(previous) || unicode.IsUpper(previous) && nextLower {
				words, word = append(words, string(word)), nil
			}
		}
		word = append(word, unicode.ToLower(r))
	}
	if len(word) > 0 {
		words = append(words, string(word))
	}
	return words
}

// HasFamilyAt reports whether the model declares a family for this depth.
func HasFamilyAt(m manifest.Model, depth string) bool {
	return slices.ContainsFunc(m.Inputs, func(in manifest.Input) bool { return in.Family != "" && in.Depth == depth })
}

func (m Model) NeedsJava(depth string) bool {
	return m.RunsFamilies(depth) || m.RunsInductive(depth) || (m.Kind == "quint" && m.Depths[depth].Exhaustive != nil && slices.Contains(m.Stages, "exhaustive") &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && p.ChecksStage("exhaustive") }))
}

// RunsInductive reports whether the run checks a selected inductive hold at depth with Apalache: in
// the inductive stage, or, where the run selects exhaustive, the inductive baseline alone, which
// the TLC searches of the hold's faults read as their base.
func (m Model) RunsInductive(depth string) bool {
	d := m.Depths[depth]
	return m.Kind == "quint" && d.Inductive != nil &&
		(slices.Contains(m.Stages, "inductive") || d.Exhaustive != nil && slices.Contains(m.Stages, "exhaustive")) &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && p.ChecksStage("inductive") })
}

func (m Model) RunsFamilies(depth string) bool {
	return m.Kind == "quint" && depth == "deep" && slices.Contains(m.Stages, "exhaustive") &&
		HasFamilyAt(m.Model, depth) &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && FamilyHold(p) })
}

// FamilyHold reports whether a TLC family can check this property.
func FamilyHold(p manifest.Property) bool {
	return p.ChecksStage("exhaustive") && p.Kind == "hold" && !p.Temporal
}
