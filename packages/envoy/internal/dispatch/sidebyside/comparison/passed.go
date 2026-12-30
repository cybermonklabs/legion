package comparison

import (
	"cmp"
	"slices"
)

// Rule is a way in which two values that are not equal pass, or, with LeftOut, why a value is not
// compared: a side that holds it another number of times, or as another JSON kind, still differs.
type Rule struct {
	Name, Why string
	LeftOut   bool
}

// Passed is a place where a rule let two values pass, and how often: a header or a member of the answers of
// Route, a member of what it published, or a column of Table that it wrote.
type Passed struct {
	Rule    string `json:"rule,omitempty"`
	Why     string `json:"why"`
	LeftOut bool   `json:"left_out,omitempty"`
	Place   string `json:"place"`
	Table   string `json:"table,omitempty"`
	Route   string `json:"route"`
	Count   int    `json:"count"`
}

type passedAt struct{ rule, why, place, route string }

type use struct {
	rule   Rule
	within string
}

func (u use) at(place string) string {
	if u.within == "" {
		return place
	}
	return place + " " + u.within
}

// Order sorts notes by what they say and then by where.
func (p Passed) Order(other Passed) int {
	return cmp.Or(cmp.Compare(p.Rule, other.Rule), cmp.Compare(p.Why, other.Why), cmp.Compare(p.Place, other.Place), cmp.Compare(p.Route, other.Route))
}

// Passed answers the places where a rule held, each once.
func (c *Context) Passed() []Passed {
	noted := make([]Passed, 0, len(c.passed))
	for _, at := range c.passed {
		noted = append(noted, *at)
	}
	slices.SortFunc(noted, Passed.Order)
	return noted
}

// Note records that the caller let two values at place pass by a rule of its own.
func (c *Context) Note(rule Rule, place string) {
	c.note(rule, "", place)
}

func (c *Context) note(rule Rule, table, place string) {
	if c.probing || c.quiet {
		return
	}
	at := passedAt{rule: rule.Name, why: rule.Why, place: place, route: c.route}
	if c.passed[at] == nil {
		c.passed[at] = &Passed{Rule: rule.Name, Why: rule.Why, LeftOut: rule.LeftOut, Place: place, Table: table, Route: c.route}
	}
	c.passed[at].Count++
}

func (c *Context) take(rule Rule) bool {
	used := use{rule: rule, within: Pointer(c.within)}
	if !c.probing && !slices.Contains(c.used, used) {
		c.used = append(c.used, used)
	}
	return true
}

func (c *Context) judged(table, place string, same func() bool) bool {
	c.used, c.written, c.within = c.used[:0], c.written[:0], ""
	passed := same()
	if passed {
		for _, used := range c.used {
			c.note(used.rule, table, used.at(place))
		}
		for _, times := range c.written {
			c.noteTimes(table, times.at(place), times)
		}
	}
	c.used, c.written, c.within = c.used[:0], c.written[:0], ""
	return passed
}

func leftOut(why string) Rule { return Rule{Why: why, LeftOut: true} }

func (c *Context) leave(table, place, why string) {
	c.note(leftOut(why), table, place)
}

var (
	aGeneratedID = Rule{Name: "a generated id", Why: "a UUID, a token <prefix>_<20 or more characters> or 32 or more hex digits is matched, with one of the same form, " +
		"through one map from the base's value to the head's, learned where it first appears; a value both sides name alike pairs with itself"}
	aPageToken = Rule{Name: "a page token", Why: "it is decoded: the place in the list must be equal, the continuation's id is matched as a generated id and its expiry as a time"}
	aTime      = Rule{Name: "a time within the run", Why: "each side made it within the same request and its settle, or after the same request and before the next, or at its boot"}
	aPastTime  = Rule{Name: "a time that a request counts back from its own", Why: "it lies as far before that request on both sides, give or take the longer of the request's two spans"}
	aLaterTime = Rule{Name: "a time past the run", Why: "the two lie as far apart as the sides ran the request that made it, give or take the time each spent on it, or, to the " +
		"millisecond, as two times that both sides made at one request before; a pair matched once is matched again"}
	aWholeSecond = Rule{Name: "a time named to the whole second", Why: "some moment of its second on the one side lies at the same step of the run as some moment of the other's"}
	aSize        = Rule{Name: "the size of a document's version", Why: "it is the size of each side's own text of a version, and the two texts say the same: a time in them is written without its fraction's last zeros"}
	aPlace       = Rule{Name: "the place of a block in its document's text", Why: "each block of the answer lies where it does in one text of the base, moved by the zeros that the times before it in that text lack on the one side"}
	aNumber      = Rule{Name: "a sequence's number", Why: "a column a sequence fills, or one that names a row by such a number, is matched through the same map as a generated id"}
	aTransaction = Rule{Name: "a transaction id", Why: "both servers' transactions draw on one database server's counter, so it is matched through the same map as a generated id"}
	aTokenPart   = Rule{Name: "a personal token's prefix or hash", Why: "it is paired by the two tokens themselves, which the sides' answers show"}
	aSealedToken = Rule{Name: "a sealed GitHub token", Why: "it is sealed under a random nonce: the run opens it with the worlds' key, as the server does for the row's own connection, and compares the token it holds"}
	aBodyTag     = Rule{Name: "an ETag that digests its body", Why: "on both sides it is the digest of the body beside it, and the two bodies are compared by their members"}
	aTag         = Rule{Name: "an ETag", Why: "it is no digest of the body beside it on either side, and is matched as a generated id: the bodies differ by what is matched in them, or the answer has none"}
	aSealedTag   = Rule{Name: "a question map's ETag", Why: "it is sealed under a random nonce: it is authenticated with the side's key and captured associated data, and what it holds is compared as a body's members are"}
	aLength      = Rule{Name: "a Content-Length", Why: "the two differ by as many bytes as the two bodies do, or one side states none, since only the other's body fits in the server's write buffer of 2048 bytes"}
	aSettleMark  = Rule{Name: "a settlement's mark", Why: "a save marks its document and the settlement clears the mark, in one transaction or in two, and before the next save's mark or after it, by which of them gets to the document first: " +
		"each mark that a save sets and whether the request leaves it cleared are compared, and not the transaction that clears it"}
	aLoneTime    = Rule{Name: "a time's fraction, shown by one time", Why: "one side wrote it to thousandths or millionths of a second where the other wrote more digits. A time of the finer form ends in " +
		"three zeros once in a thousand, so a place where that side wrote one time does not show whether it writes fewer digits: compare it by hand"}
	aCommitOrder = Rule{Name: "the order of rows that two transactions numbered", Why: "the two sides' transactions took their numbers in another order; rows of one transaction, and events of any, are held to their order"}
)
