"""python3 -I repair.py <tree>: the repair of part 4 (#23279), on the files of e0b235759b7e"""
import sys

E = sys.argv[1] + "/packages/envoy/"


def change(path, *pairs):
    text = open(path, encoding="utf-8").read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:90]!r}")
        text = text.replace(old, new)
    open(path, "w", encoding="utf-8").write(text)


change(
    E + "internal/cipher/signinlog/signinlog.go",
    (
        """const MessageWithoutLine = "natscallout: sign-ins without a line"
""",
        """const MessageWithoutLine = "natscallout: sign-ins without a line"

// The members of a line with MessageWithoutLine: the program that wrote it, and how many sign-ins it let in and
// refused without a Line.
const (
	MemberProgram = "program"
	MemberLetIn   = "let_in"
	MemberRefused = "refused"
)
""",
    ),
)

change(
    E + "internal/cipher/natscallout/decision_log.go",
    (
        """signinlog.MessageWithoutLine, "program", a.deps.Program, "let_in", letIn, "refused", refused)""",
        """signinlog.MessageWithoutLine, signinlog.MemberProgram, a.deps.Program, signinlog.MemberLetIn, letIn, signinlog.MemberRefused, refused)""",
    ),
    (
        """	case labelOperatorNotHeld:
		return refused.Cause != nil
""",
        """	case labelOperatorNotHeld:
		return refused.HoldUnread
""",
    ),
)

change(
    E + "internal/cipher/natscallout/decide.go",
    (
        """// Refusal is why a connection is refused. Session is set where the session's stored path or list refuses it,
// and names the session for the log alone.
type Refusal struct {
	Label, Reason string
	Session       string
	Cause         error
}
""",
        """// Refusal is why a connection is refused. Session is set where the session's stored path or list refuses it,
// and names the session for the log alone. HoldUnread is set where a held hold would let the user in and the
// hold could not be read.
type Refusal struct {
	Label, Reason string
	Session       string
	Cause         error
	HoldUnread    bool
}
""",
    ),
    (
        """		if _, whileHeld, err := operatorDecision(entry, user, layout, natsgrant.OperatorPhaseHeld); !whileHeld && err == nil {
			holdErr = nil
		}
		return Decision{}, refuse(labelOperatorNotHeld, operatorNotHeldReason(user)).because(holdErr)
""",
        """		refused := refuse(labelOperatorNotHeld, operatorNotHeldReason(user)).because(holdErr)
		if holdErr != nil {
			_, whileHeld, err := operatorDecision(entry, user, layout, natsgrant.OperatorPhaseHeld)
			refused.HoldUnread = whileHeld || err != nil
		}
		return Decision{}, refused
""",
    ),
)

change(
    E + "internal/cipher/signinlog/compare.go",
    (
        """	payload, written := entry, members["time"]
	if inside, ok := members["jsonPayload"]; ok {
		payload, written, members = inside, members["timestamp"], nil
""",
        """	written := members["time"]
	if payload, ok := members["jsonPayload"]; ok {
		written, members = members["timestamp"], nil
""",
    ),
    (
        """		if line.Program == program {
			l.Lines""",
        """		if line.Program == program {
			if line.Connection == "" || line.Answer == "" {
				return fmt.Errorf("%q: a line without its connection or its answer", Message)
			}
			l.Lines""",
    ),
    (
        """		var count struct {
			Program string `json:"program"`
			LetIn   int64  `json:"let_in"`
			Refused int64  `json:"refused"`
		}
		var at time.Time
		if err := json.Unmarshal(written, &at); err != nil {
			return fmt.Errorf("%q: %w", MessageWithoutLine, err)
		}
		if err := unmarshalWhole(payload, &count); err != nil {
			return fmt.Errorf("%q: %w", MessageWithoutLine, err)
		}
		if count.Program == program {
			l.WithoutLine = append(l.WithoutLine, WithoutLine{At: at, LetIn: count.LetIn, Refused: count.Refused})
			return nil
		}
""",
        """		var by string
		if err := json.Unmarshal(members[MemberProgram], &by); err != nil || by == "" {
			return fmt.Errorf("%q: %s is no name", MessageWithoutLine, MemberProgram)
		}
		if by == program {
			var at time.Time
			letIn, noLetIn := countOf(members, MemberLetIn)
			refused, noRefused := countOf(members, MemberRefused)
			if err := errors.Join(json.Unmarshal(written, &at), noLetIn, noRefused); err != nil {
				return fmt.Errorf("%q: %w", MessageWithoutLine, err)
			}
			l.WithoutLine = append(l.WithoutLine, WithoutLine{At: at, LetIn: letIn, Refused: refused})
			return nil
		}
""",
    ),
    (
        """func unmarshalWhole(""",
        """func countOf(members map[string]json.RawMessage, name string) (int64, error) {
	var count *int64
	if err := unmarshalWhole(members[name], &count); err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	if count == nil || *count < 0 {
		return 0, fmt.Errorf("%s is no count", name)
	}
	return *count, nil
}

func unmarshalWhole(""",
    ),
    (
        """// Who is a connection's name with its user.
type Who struct{ Name, User string }

// SessionOn stands for every session on a path, legacy where the path is empty.
func SessionOn(path string) Who { return Who{Name: "session/" + cmp.Or(path, "legacy")} }
""",
        """// Who is a connection's name with its user, or every session on a path (SessionOn).
type Who struct {
	Name, User string
	onPath     bool
}

// SessionOn stands for every session on a path, legacy where the path is empty.
func SessionOn(path string) Who {
	return Who{Name: "session/" + cmp.Or(path, "legacy"), onPath: true}
}
""",
    ),
    (
        """	return Who{line.Name, line.User}
}

// Comparison""",
        """	return Who{Name: line.Name, User: line.User}
}

// Comparison""",
    ),
    (
        """	NotCompared []Who // expected, and never compared with a yes of both
	LetIn       int64 // the sign-ins that one of the two let in
	Holes       int64 // those of them that were not compared
}
""",
        """	NotCompared []Who // expected, and never compared with a yes of both and nothing excused
	LetIn       int64 // the sign-ins that one of the two let in
	Holes       int64 // those of them that were not compared
	Excused     int   // compared, but for a link or list that was new at Cipher and not yet at the judge

	SessionsNotCompared []string // let in by Cipher, and never compared with a yes of both
}
""",
    ),
    (
        """		labelsSince:   map[string]int64{},
""",
        """		labelsSince:   map[labelOf]int64{},
""",
    ),
    (
        """		comparedAtAny: map[Who]bool{},
	}
	for _, line := range lines[0] {
		for _, label := range []string{line.Link, line.List} {
			if _, known := c.labelsSince[label]; !known && label != "" {
				c.labelsSince[label] = line.At
			}
		}
	}
""",
        """		comparedAtAny: map[Who]bool{},
		sessionsMet:   map[place]bool{},
	}
	for _, line := range lines[0] {
		for _, of := range []labelOf{{label: line.Link}, {label: line.List}, {line.Name, line.Link}, {line.Name, line.List}} {
			if _, known := c.labelsSince[of]; !known && of.label != "" {
				c.labelsSince[of] = line.At
			}
		}
	}
""",
    ),
    (
        """type comparing struct {
	Comparison
	labelsSince     map[string]int64
	rows            map[Row]*Row
	letIn, compared map[place]bool
	comparedAtAny   map[Who]bool
}
""",
        """type labelOf struct{ session, label string }

type comparing struct {
	Comparison
	labelsSince     map[labelOf]int64
	rows            map[Row]*Row
	letIn, compared map[place]bool
	comparedAtAny   map[Who]bool
	sessions        []place
	sessionsMet     map[place]bool
}
""",
    ),
    (
        """	differs := false
	for program, lines := range s {
		for _, again := range lines {
			differs = c.differ(said[program], again) || differs
		}
	}
	row, hub, compared := c.row(said), cmp.Or(said[0].Hub, said[1].Hub), false
	switch {
""",
        """	compared := len(s[0]) > 0 && len(s[1]) > 0 && bothDecided(said[0], said[1])
	differs, excused := false, false
	compare := func(a, b Line) {
		apart, passed := c.differ(s[0], a, b)
		differs, excused = differs || apart, excused || passed
	}
	for program, lines := range s {
		surest := said[program]
		for _, again := range lines {
			compare(surest, again)
			if again.Answer == Yes && !bothDecided(surest, again) {
				said[program], compared = again, false
			}
		}
	}
	if compared {
		compare(said[0], said[1])
	}
	row, hub := c.row(said), cmp.Or(said[0].Hub, said[1].Hub)
	switch {
""",
    ),
    (
        """	case !bothDecided(said[0], said[1]):
		row.Undecided++
		c.countUndecided(said)
	case c.differ(said[0], said[1]) || differs:
		row.Different++
		compared = true
	default:
		row.Same++
		compared = true
	}
	if said[0].Answer == Yes {
		c.letIn[place{hub, whoOf(said[0])}] = true
	}
""",
        """	case !compared:
		row.Undecided++
		c.countUndecided(said)
	case differs:
		row.Different++
	default:
		row.Same++
	}
	if compared && excused {
		c.Excused++
	}
	session := place{hub, Who{Name: said[0].Name}}
	if said[0].Answer == Yes {
		c.letIn[place{hub, whoOf(said[0])}] = true
		if said[0].Kind == "session" {
			c.sessions = append(c.sessions, session)
		}
	}
""",
    ),
    (
        """	if compared && said[0].Answer == Yes && said[1].Answer == Yes {
		c.compared[place{hub, whoOf(said[0])}] = true
		c.comparedAtAny[whoOf(said[0])] = true
		c.comparedAtAny[Who{said[0].Name, said[0].User}] = true
	}
""",
        """	if !compared || said[0].Answer != Yes || said[1].Answer != Yes {
		return
	}
	c.sessionsMet[session] = true
	if !excused {
		c.compared[place{hub, whoOf(said[0])}] = true
		c.comparedAtAny[whoOf(said[0])] = true
		c.comparedAtAny[Who{Name: said[0].Name, User: said[0].User}] = true
	}
""",
    ),
    (
        """	return !a.Undecided && !b.Undecided && a.Unread == b.Unread && !slices.Contains(strings.Fields(a.Unread), "hold")
""",
        """	return !a.Undecided && !b.Undecided && a.Unread == b.Unread && (a.Unread == "" || a.Unread == "ends")
""",
    ),
    (
        """func (c *comparing) differ(a, b Line) bool {
	fields := c.fieldsApart(a, b)
	if !bothDecided(a, b) || fields == "" {
		return false
	}
""",
        """func (c *comparing) differ(cipher []Line, a, b Line) (differs, excused bool) {
	if !bothDecided(a, b) {
		return false, false
	}
	fields, excused := c.fieldsApart(cipher, a, b)
	if fields == "" {
		return false, excused
	}
""",
    ),
    (
        """		group.First = append(group.First, [2]Line{a, b})
	}
	return true
}

func (c *comparing) fieldsApart(a, b Line) string {
	if a.Answer != b.Answer {
		return "answer"
	}
	var apart []string
""",
        """		group.First = append(group.First, [2]Line{a, b})
	}
	return true, excused
}

func (c *comparing) fieldsApart(cipher []Line, a, b Line) (fields string, excused bool) {
	if a.Answer != b.Answer {
		return "answer", false
	}
	sameLabel := func(label func(Line) string) bool {
		if label(a) == label(b) {
			return true
		}
		isNew := c.onlyNewAtCipher(cipher, label, label(a), label(b))
		excused = excused || isNew
		return isNew
	}
	var apart []string
""",
    ),
    (
        """		{"link", c.sameLabel(a, b, a.Link, b.Link)},
		{"list", c.sameLabel(a, b, a.List, b.List)},
""",
        """		{"link", sameLabel(func(line Line) string { return line.Link })},
		{"list", sameLabel(func(line Line) string { return line.List })},
""",
    ),
    (
        """	return strings.Join(apart, ", ")
}

func (c *comparing) sameLabel(a, b Line, ofA, ofB string) bool {
	return ofA == ofB || c.isNew(ofA, a.At) || c.isNew(ofB, b.At)
}

func (c *comparing) isNew(label string, at int64) bool {
	since, known := c.labelsSince[label]
	return known && max(at-since, since-at) <= labelIsNewForMillis
}
""",
        """	return strings.Join(apart, ", "), excused
}

func (c *comparing) onlyNewAtCipher(cipher []Line, label func(Line) string, compared ...string) bool {
	return slices.ContainsFunc(cipher, func(line Line) bool {
		since, known := c.labelsSince[labelOf{label: label(line)}]
		if !known || line.At-since > labelIsNewForMillis {
			return false
		}
		return !slices.ContainsFunc(compared, func(of string) bool {
			since, known := c.labelsSince[labelOf{line.Name, of}]
			return of != "" && (!known || since > line.At)
		})
	})
}
""",
    ),
    (
        """	c.NotCompared = slices.Compact(c.NotCompared)
	return c.Comparison
""",
        """	c.NotCompared = slices.Compact(c.NotCompared)
	for _, session := range c.sessions {
		if !c.sessionsMet[session] {
			c.SessionsNotCompared = append(c.SessionsNotCompared, session.who.Name)
			c.sessionsMet[session] = true
		}
	}
	return c.Comparison
""",
    ),
    (
        """	for _, who := range c.NotCompared {
		fmt.Fprintf(&text, "not compared with a yes of both: %s\\n", strings.TrimSpace(who.Name+" "+who.User))
	}
""",
        """	fmt.Fprintf(&text, "excused: %d sign-ins with a link or list that was new at %s and not yet at %s; a name counts as compared only by a sign-in without one\\n", c.Excused, Cipher, Judge)
	for _, who := range c.NotCompared {
		fmt.Fprintf(&text, "not compared with a yes of both: %s\\n", strings.TrimSpace(who.Name+" "+who.User))
	}
	if never := c.SessionsNotCompared; len(never) > 0 {
		fmt.Fprintf(&text, "sessions that %s let in and that were never compared with a yes of both: %d, the first %s\\n", Cipher, len(never), strings.Join(never[:min(len(never), mostExamples)], ", "))
	}
""",
    ),
)

change(
    E + "cmd/envoy-admin/main.go",
    (
        """func namedSession(flags *flag.FlagSet, session string) (named, why string) {
	empty := ""
	flags.Visit(func(option *flag.Flag) {
		if option.Value.String() == "" {
			empty = option.Name
		}
	})
	if empty != "" {
		return "", "--" + empty + " needs a value"
	}
""",
        """func emptyFlag(flags *flag.FlagSet) (why string) {
	flags.Visit(func(option *flag.Flag) {
		if option.Value.String() == "" {
			why = "--" + option.Name + " needs a value"
		}
	})
	return why
}

func namedSession(flags *flag.FlagSet, session string) (named, why string) {
	if why := emptyFlag(flags); why != "" {
		return "", why
	}
""",
    ),
)

change(
    E + "cmd/envoy-admin/hub.go",
    (
        """                    BROKER_NATS_PATHS_LET_IN has them: legacy,native (the
                    default) or legacy.
""",
        """                    BROKER_NATS_PATHS_LET_IN has them: legacy,native (the
                    default) or legacy. Leave it out where
                    BROKER_NATIVE_NATS_URLS is set too, and give native where
                    BROKER_NATS_URLS names the new servers alone.
""",
    ),
    (
        """	expected := []signinlog.Who{signinlog.SessionOn("legacy")}
	switch *paths {
	case "legacy":
	case "legacy,native":
		expected = append(expected, signinlog.SessionOn("native"))
	default:
		return wrong("--paths takes legacy,native or legacy")
	}
""",
        """	var expected []signinlog.Who
	switch *paths {
	case "legacy,native", "legacy", "native":
		for path := range strings.SplitSeq(*paths, ",") {
			expected = append(expected, signinlog.SessionOn(path))
		}
	default:
		return wrong("--paths takes legacy,native, legacy or native")
	}
""",
    ),
    (
        """	if *cipherFile == "" ||""",
        """	if why := emptyFlag(flags); why != "" {
		return wrong(why)
	}
	if *cipherFile == "" ||""",
    ),
)
