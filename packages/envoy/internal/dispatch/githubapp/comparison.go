package githubapp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// comparisonResponseLimit bounds the bytes a compare read takes of GitHub's answer. The read keeps
// only the status and the merge base as the answer arrives (decodeComparison), so this bound is on
// the transfer alone, not on what the read holds. GitHub sends each commit object the answer names
// (base_commit, merge_base_commit and the one commit of page 2) whole, with its signed text
// (verification.payload), on every page, and the signed text holds the commit's whole message: on
// 2027-01-02 the squash of theorem-labs/agent-infra#28277 (22bfed927f) carried 1,724,755 bytes
// there, and the compare 9ed3e15d...22bfed92, behind by one, answered 1,803,730 bytes, past
// responseLimit. PollResponseLimit, the package's bound for large answers, holds three commit
// objects of about 5 MiB each.
const comparisonResponseLimit = PollResponseLimit

// comparisonAnswer is what the compare reads keep of GitHub's answer: its status, and the SHA of
// its merge base commit, where merge_base_commit is an object.
type comparisonAnswer struct {
	Status       string
	MergeBase    bool
	MergeBaseSHA string
}

// comparisonRead is GitHub's answer to one compare read. A 2xx answer is decoded into answer, or
// its failure to decode is decodeErr; any other answer is body, whole, for the caller to classify
// by status.
type comparisonRead struct {
	path      string
	status    int
	header    http.Header
	body      []byte
	answer    comparisonAnswer
	decodeErr error
}

// readComparison reads GitHub's three-dot compare base...head in owner/repo, page 2 of one commit,
// whose every page carries the status, while page 1 alone carries the changed files. It keeps of a
// 2xx answer only what decodeComparison keeps, as the answer arrives, within
// comparisonResponseLimit. A failure to read the answer is the error, as Read names it (a body past
// the bound is the *ResponseTooLargeError).
func (c *Client) readComparison(ctx context.Context, token, owner, repo, base, head string) (comparisonRead, error) {
	read := comparisonRead{path: RepoPath(owner, repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=1&page=2"}
	var err error
	read.body, read.status, read.header, read.decodeErr, err = c.readRESTStream(ctx, http.MethodGet, c.base+read.path, token,
		restOptions{scope: c.TokenScope(token), limit: comparisonResponseLimit, raw: true},
		func(body io.Reader) error {
			answer, err := decodeComparison(body)
			read.answer = answer
			return err
		})
	if read.decodeErr != nil {
		read.decodeErr = fmt.Errorf("decode the comparison of %s/%s %s...%s: %w", owner, repo, base, head, read.decodeErr)
	}
	return read, err
}

// comparisonKept bounds each string decodeComparison keeps, an object key among them: a status or a
// SHA is far shorter.
const comparisonKept = 128

// comparisonDepth bounds how deep decodeComparison reads nested values. GitHub's answer nests six
// deep.
const comparisonDepth = 64

type comparisonField int

const (
	skippedField comparisonField = iota
	answerField
	statusField
	mergeBaseField
	mergeBaseSHAField
)

// decodeComparison reads GitHub's compare answer from r as it arrives and keeps only the answer's
// status and merge_base_commit.sha, so it holds a few kilobytes whatever the size of the answer.
// It keeps them as encoding/json decodes those two fields into a struct, except that a key must
// match exactly, as GitHub spells it: a null leaves a string as it was and sets merge_base_commit
// to none, a repeated key counts at its last place, and any other type is an error. It reads r to
// its end, and fails where r holds anything but one JSON object.
func decodeComparison(r io.Reader) (comparisonAnswer, error) {
	s := comparisonScan{in: bufio.NewReader(r)}
	b, err := s.next()
	if err == nil {
		err = s.value(b, 0, answerField)
	}
	for err == nil {
		if b, err = s.in.ReadByte(); err == io.EOF {
			return s.out, nil
		}
		if err == nil && !jsonSpace(b) {
			err = fmt.Errorf("the answer has %q after its JSON value", b)
		}
	}
	return comparisonAnswer{}, err
}

type comparisonScan struct {
	in   *bufio.Reader
	out  comparisonAnswer
	kept []byte
}

var errComparisonEnds = errors.New("the answer ends inside its JSON value")

// read is the next byte of the answer; the answer's end there is errComparisonEnds.
func (s *comparisonScan) read() (byte, error) {
	b, err := s.in.ReadByte()
	if err == io.EOF {
		return 0, errComparisonEnds
	}
	return b, err
}

// next is the next byte of the answer past any white space.
func (s *comparisonScan) next() (byte, error) {
	for {
		b, err := s.read()
		if err != nil || !jsonSpace(b) {
			return b, err
		}
	}
}

// value reads the value whose first byte is b, at depth, as field.
func (s *comparisonScan) value(b byte, depth int, field comparisonField) error {
	if depth > comparisonDepth {
		return fmt.Errorf("the answer nests deeper than %d", comparisonDepth)
	}
	switch field {
	case answerField:
		if b != '{' {
			return errors.New("the answer is not a JSON object")
		}
		return s.object(depth, answerField)
	case statusField, mergeBaseSHAField:
		name := "status"
		if field == mergeBaseSHAField {
			name = "merge_base_commit.sha"
		}
		switch b {
		case 'n':
			return s.literal("ull")
		case '"':
			text, long, err := s.str(true)
			if err != nil {
				return err
			}
			if long {
				return fmt.Errorf("the answer's %s is longer than %d bytes", name, comparisonKept)
			}
			if field == statusField {
				s.out.Status = text
			} else {
				s.out.MergeBaseSHA = text
			}
			return nil
		}
		return fmt.Errorf("the answer's %s is not a string", name)
	case mergeBaseField:
		switch b {
		case 'n':
			s.out.MergeBase, s.out.MergeBaseSHA = false, ""
			return s.literal("ull")
		case '{':
			s.out.MergeBase = true
			return s.object(depth, mergeBaseField)
		}
		return errors.New("the answer's merge_base_commit is not an object")
	}
	switch {
	case b == '{':
		return s.object(depth, skippedField)
	case b == '[':
		return s.array(depth)
	case b == '"':
		_, _, err := s.str(false)
		return err
	case b == 't':
		return s.literal("rue")
	case b == 'f':
		return s.literal("alse")
	case b == 'n':
		return s.literal("ull")
	case b == '-' || jsonDigit(b):
		return s.number(b)
	}
	return fmt.Errorf("the answer has %q where a JSON value starts", b)
}

// object reads the members of an object whose opening brace was read, as field.
func (s *comparisonScan) object(depth int, field comparisonField) error {
	b, err := s.next()
	if err != nil || b == '}' {
		return err
	}
	for {
		if b != '"' {
			return fmt.Errorf("the answer has %q where an object key starts", b)
		}
		key, long, err := s.str(field != skippedField)
		if err != nil {
			return err
		}
		if b, err = s.next(); err != nil {
			return err
		}
		if b != ':' {
			return fmt.Errorf("the answer has %q after an object key", b)
		}
		if b, err = s.next(); err != nil {
			return err
		}
		member := skippedField
		switch {
		case long:
		case field == answerField && key == "status":
			member = statusField
		case field == answerField && key == "merge_base_commit":
			member = mergeBaseField
		case field == mergeBaseField && key == "sha":
			member = mergeBaseSHAField
		}
		if err := s.value(b, depth+1, member); err != nil {
			return err
		}
		if b, err = s.next(); err != nil {
			return err
		}
		switch b {
		case '}':
			return nil
		case ',':
			if b, err = s.next(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the answer has %q after an object member", b)
		}
	}
}

// array reads the elements of an array whose opening bracket was read, keeping none.
func (s *comparisonScan) array(depth int) error {
	b, err := s.next()
	if err != nil || b == ']' {
		return err
	}
	for {
		if err := s.value(b, depth+1, skippedField); err != nil {
			return err
		}
		if b, err = s.next(); err != nil {
			return err
		}
		switch b {
		case ']':
			return nil
		case ',':
			if b, err = s.next(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the answer has %q after an array element", b)
		}
	}
}

// str reads a string whose opening quote was read. Where keep, it answers the string's text, or
// long where the string takes more than comparisonKept bytes of the answer; otherwise it keeps
// nothing of it.
func (s *comparisonScan) str(keep bool) (text string, long bool, err error) {
	raw := append(s.kept[:0], '"')
	for {
		b, err := s.read()
		if err != nil {
			return "", false, err
		}
		if b == '"' {
			break
		}
		if b < 0x20 {
			return "", false, errors.New("the answer has a control character in a string")
		}
		var escape [6]byte
		escape[0] = b
		size := 1
		if b == '\\' {
			if b, err = s.read(); err != nil {
				return "", false, err
			}
			escape[1], size = b, 2
			switch b {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				for ; size < len(escape); size++ {
					if b, err = s.read(); err != nil {
						return "", false, err
					}
					if !jsonHex(b) {
						return "", false, fmt.Errorf("the answer has %q in a \\u escape", b)
					}
					escape[size] = b
				}
			default:
				return "", false, fmt.Errorf("the answer has the escape \\%c", b)
			}
		}
		if keep && !long {
			if len(raw)+size > comparisonKept+1 {
				long = true
			} else {
				raw = append(raw, escape[:size]...)
			}
		}
	}
	s.kept = raw
	if !keep || long {
		return "", long, nil
	}
	if err := json.Unmarshal(append(raw, '"'), &text); err != nil {
		return "", false, fmt.Errorf("decode a string of the answer: %w", err)
	}
	return text, false, nil
}

// number reads a number whose first byte is b.
func (s *comparisonScan) number(b byte) (err error) {
	if b == '-' {
		if b, err = s.read(); err != nil {
			return err
		}
	}
	switch {
	case b == '0':
		b, err = s.read()
	case jsonDigit(b):
		b, err = s.digits()
	default:
		return fmt.Errorf("the answer has %q in a number", b)
	}
	if err == nil && b == '.' {
		if b, err = s.read(); err == nil && !jsonDigit(b) {
			return fmt.Errorf("the answer has %q in a number's fraction", b)
		}
		if err == nil {
			b, err = s.digits()
		}
	}
	if err == nil && (b == 'e' || b == 'E') {
		if b, err = s.read(); err == nil && (b == '+' || b == '-') {
			b, err = s.read()
		}
		if err == nil && !jsonDigit(b) {
			return fmt.Errorf("the answer has %q in a number's exponent", b)
		}
		if err == nil {
			b, err = s.digits()
		}
	}
	if err != nil {
		return err
	}
	return s.in.UnreadByte()
}

// digits reads past a run of digits whose first was read and answers the byte after them.
func (s *comparisonScan) digits() (byte, error) {
	for {
		b, err := s.read()
		if err != nil || !jsonDigit(b) {
			return b, err
		}
	}
}

// literal reads the rest of true, false or null, whose first letter was read.
func (s *comparisonScan) literal(rest string) error {
	for i := range len(rest) {
		b, err := s.read()
		if err != nil {
			return err
		}
		if b != rest[i] {
			return fmt.Errorf("the answer has %q in a literal", b)
		}
	}
	return nil
}

func jsonSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

func jsonDigit(b byte) bool { return '0' <= b && b <= '9' }

func jsonHex(b byte) bool { return jsonDigit(b) || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F' }
