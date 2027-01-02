package githubapp

import (
	"bufio"
	"bytes"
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
// its merge base commit, where merge_base_commit is an object. mergeBaseErr is the first value of
// merge_base_commit or of its sha of a type that encoding/json cannot take there, which fails a
// read of the merge base alone, as a read of the status alone never decoded the merge base.
type comparisonAnswer struct {
	Status       string
	MergeBase    bool
	MergeBaseSHA string
	mergeBaseErr error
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
// 200 only what decodeComparison keeps, as the answer arrives, within comparisonResponseLimit; any
// other answer is read whole within responseLimit, as Read reads it. A failure to read the answer
// is the error, as Read names it (a body past its bound is the *ResponseTooLargeError).
func (c *Client) readComparison(ctx context.Context, token, owner, repo, base, head string) (comparisonRead, error) {
	read := comparisonRead{path: RepoPath(owner, repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=1&page=2"}
	var err error
	read.body, read.status, read.header, read.decodeErr, err = c.readRESTStream(ctx, http.MethodGet, c.base+read.path, token,
		restOptions{scope: c.TokenScope(token), limit: responseLimit, streamLimit: comparisonResponseLimit, raw: true, wantStatus: http.StatusOK},
		func(body io.Reader) error {
			answer, err := decodeComparison(body)
			read.answer = answer
			return err
		})
	decoding := func(err error) error {
		return fmt.Errorf("decode the comparison of %s/%s %s...%s: %w", owner, repo, base, head, err)
	}
	if read.decodeErr != nil {
		read.decodeErr = decoding(read.decodeErr)
	}
	if read.answer.mergeBaseErr != nil {
		read.answer.mergeBaseErr = decoding(read.answer.mergeBaseErr)
	}
	return read, err
}

// comparisonKept bounds the bytes of the answer that decodeComparison keeps of a string, a key or
// a value: 768, six times 128, since an escape takes at most six bytes for each byte it gives. A
// string that takes more is longer than 128 bytes, longer than any status, SHA or key it looks for,
// so it keeps "" in its place, a value that no caller takes either.
const comparisonKept = 6 * 128

// comparisonDepth bounds how deep decodeComparison reads nested values: past it, the answer fails.
// GitHub's answer nests six deep; encoding/json's bound is 10,000.
const comparisonDepth = 512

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
// It keeps them as encoding/json decodes the answer into a struct of those two fields: a key
// matches without regard to case, a repeated key counts at its last place, a null leaves a string
// as it was and sets merge_base_commit to none, and a status of another type fails. A
// merge_base_commit or sha of another type fails a read of the merge base alone (mergeBaseErr). It
// reads r to its end, and fails where r holds anything but one JSON value, or one nested deeper
// than comparisonDepth.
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
		switch b {
		case '{':
			return s.object(depth, answerField)
		case 'n':
			return s.literal("ull")
		}
		return errors.New("the answer is not a JSON object")
	case statusField, mergeBaseSHAField:
		switch b {
		case 'n':
			return s.literal("ull")
		case '"':
			text, err := s.text()
			if err != nil {
				return err
			}
			if field == statusField {
				s.out.Status = text
			} else {
				s.out.MergeBaseSHA = text
			}
			return nil
		}
		if field == statusField {
			return errors.New("the answer's status is not a string")
		}
		s.mergeBaseMistyped("the answer's merge_base_commit.sha is not a string")
	case mergeBaseField:
		switch b {
		case 'n':
			s.out.MergeBase, s.out.MergeBaseSHA = false, ""
			return s.literal("ull")
		case '{':
			s.out.MergeBase = true
			return s.object(depth, mergeBaseField)
		}
		s.mergeBaseMistyped("the answer's merge_base_commit is not an object")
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
		raw, escaped, err := s.str(field != skippedField)
		if err != nil {
			return err
		}
		member := skippedField
		switch {
		case field == answerField && keyIs(raw, escaped, statusKey):
			member = statusField
		case field == answerField && keyIs(raw, escaped, mergeBaseKey):
			member = mergeBaseField
		case field == mergeBaseField && keyIs(raw, escaped, shaKey):
			member = mergeBaseSHAField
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

// str reads a string whose opening quote was read. Where keep, it answers the string as the answer
// spells it, quotes included, in scratch that the next str reuses, and whether it holds an escape.
// It answers nil where not keep, and where the string takes more than comparisonKept bytes.
func (s *comparisonScan) str(keep bool) (raw []byte, escaped bool, err error) {
	raw = append(s.kept[:0], '"')
	long := false
	for {
		b, err := s.read()
		if err != nil {
			return nil, false, err
		}
		if b == '"' {
			break
		}
		if b < 0x20 {
			return nil, false, errors.New("the answer has a control character in a string")
		}
		var escape [6]byte
		escape[0] = b
		size := 1
		if b == '\\' {
			escaped = true
			if b, err = s.read(); err != nil {
				return nil, false, err
			}
			escape[1], size = b, 2
			switch b {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				for ; size < len(escape); size++ {
					if b, err = s.read(); err != nil {
						return nil, false, err
					}
					if !jsonHex(b) {
						return nil, false, fmt.Errorf("the answer has %q in a \\u escape", b)
					}
					escape[size] = b
				}
			default:
				return nil, false, fmt.Errorf("the answer has the escape \\%c", b)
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
	raw = append(raw, '"')
	s.kept = raw
	if !keep || long {
		return nil, false, nil
	}
	return raw, escaped, nil
}

// text reads a string value whose opening quote was read and answers its text, or "" where it
// takes more than comparisonKept bytes.
func (s *comparisonScan) text() (string, error) {
	raw, _, err := s.str(true)
	if err != nil || raw == nil {
		return "", err
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", fmt.Errorf("decode a string of the answer: %w", err)
	}
	return text, nil
}

// The keys decodeComparison looks for, as GitHub spells them.
var (
	statusKey    = []byte("status")
	mergeBaseKey = []byte("merge_base_commit")
	shaKey       = []byte("sha")
)

// keyIs is whether raw, a key that str kept, matches key as encoding/json matches a field's name:
// exactly or without regard to case (bytes.EqualFold). A key with no escape is matched where it
// lies, with no copy; raw is nil for a key that str did not keep, which matches nothing.
func keyIs(raw []byte, escaped bool, key []byte) bool {
	if raw == nil {
		return false
	}
	if !escaped {
		return bytes.EqualFold(raw[1:len(raw)-1], key)
	}
	var text string
	return json.Unmarshal(raw, &text) == nil && bytes.EqualFold([]byte(text), key)
}

// mergeBaseMistyped keeps why as mergeBaseErr where no earlier value set it.
func (s *comparisonScan) mergeBaseMistyped(why string) {
	if s.out.mergeBaseErr == nil {
		s.out.mergeBaseErr = errors.New(why)
	}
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
