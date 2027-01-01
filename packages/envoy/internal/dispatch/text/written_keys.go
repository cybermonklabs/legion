package text

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts/keyshape"
)

const (
	// WrittenKeyGapShape is one character that a person may write between a key's project and its number.
	WrittenKeyGapShape = `[-\s]`
	// WrittenNumberShape is the number of a key as a person writes it, leading zeros included.
	WrittenNumberShape = `[0-9]{1,9}`
)

// WrittenProjectShape is the project of a key as a person writes it, in either case.
var WrittenProjectShape = strings.ReplaceAll(keyshape.ProjectKeyShape, "A-Z", "A-Za-z")

var (
	writtenIssueKey    = regexp.MustCompile(`^(` + WrittenProjectShape + `)` + WrittenKeyGapShape + `+(` + WrittenNumberShape + `)$`)
	compactIssueKey    = regexp.MustCompile(`^` + WrittenProjectShape + WrittenNumberShape + `$`)
	writtenIssueNumber = regexp.MustCompile(`^` + WrittenNumberShape + `$`)
	writtenKeyInWord   = regexp.MustCompile(`(` + WrittenProjectShape + `)-(` + WrittenNumberShape + `)`)
)

func WrittenIssueKey(q string) (string, bool) {
	match := writtenIssueKey.FindStringSubmatch(strings.TrimSpace(q))
	if match == nil {
		return "", false
	}
	return writtenKey(match[1], match[2])
}

func WrittenIssueNumber(q string) (int, bool) {
	if !writtenIssueNumber.MatchString(q) {
		return 0, false
	}
	number, _ := strconv.Atoi(q)
	return number, true
}

func CompactIssueKeys(q string) []string {
	compact := strings.TrimSpace(q)
	if !compactIssueKey.MatchString(compact) {
		return nil
	}
	var keys []string
	for split := len(compact) - 1; split >= 2 && len(compact)-split <= 9 && IsDigitByte(compact[split]); split-- {
		if key, ok := writtenKey(compact[:split], compact[split:]); ok && split <= 10 {
			keys = append(keys, key)
		}
	}
	return keys
}

type WrittenKeyAt struct {
	Start, End int
	Key        string
}

func WrittenIssueKeysIn(word string) []WrittenKeyAt {
	var keys []WrittenKeyAt
	for _, at := range writtenKeyInWord.FindAllStringSubmatchIndex(word, -1) {
		key, _ := writtenKey(word[at[2]:at[3]], word[at[4]:at[5]])
		keys = append(keys, WrittenKeyAt{Start: at[0], End: at[1], Key: key})
	}
	return keys
}

func writtenKey(project, digits string) (string, bool) {
	number, err := strconv.Atoi(digits)
	if err != nil || number == 0 {
		return "", false
	}
	return strings.ToUpper(project) + "-" + strconv.Itoa(number), true
}
