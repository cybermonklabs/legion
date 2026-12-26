package enum

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/reuse"
)

type lineInput struct {
	world   reuse.AnswerMap
	records []lineRecord
	class   string
}

type lineRecord struct {
	complete bool
	result   reuse.Result
	reads    []reuse.Read
}

// readLine reads a line back into the input it gives the proved rule, by the form Oracle.lean
// states and by no function that renders one. A line that reads back into the input it was
// rendered from is the line of that input alone.
func readLine(line string) (lineInput, error) {
	world, records, found := strings.Cut(line, "\t")
	if !found || strings.Contains(records, "\t") {
		return lineInput{}, fmt.Errorf("the line %q is not a world, a tab and the records", line)
	}
	input := lineInput{world: reuse.AnswerMap{}}
	pairs, err := readPairs(world)
	if err != nil {
		return lineInput{}, err
	}
	for _, read := range pairs {
		if _, twice := input.world[read.Question]; twice {
			return lineInput{}, fmt.Errorf("the world %q answers %+v twice", world, read.Question)
		}
		input.world[read.Question] = read.Answer
	}
	if records == "" {
		input.class = NoRecordSent
		return input, nil
	}
	for record := range strings.SplitSeq(records, ";") {
		read, err := readRecord(record)
		if err != nil {
			return lineInput{}, err
		}
		input.records = append(input.records, read)
	}
	input.class = classSent(input)
	return input, nil
}

func readRecord(record string) (lineRecord, error) {
	parts := strings.Split(record, ":")
	if len(parts) != 3 || parts[0] != "0" && parts[0] != "1" {
		return lineRecord{}, fmt.Errorf("the record %q is not a completeness, a result and the reads", record)
	}
	kind, hash, err := readTwo(parts[1], "~")
	if err != nil {
		return lineRecord{}, err
	}
	reads, err := readPairs(parts[2])
	return lineRecord{
		complete: parts[0] == "1", result: reuse.Result{Kind: reuse.ResultKind(kind), Hash: hash}, reads: reads,
	}, err
}

func readPairs(pairs string) ([]reuse.Read, error) {
	if pairs == "" {
		return nil, nil
	}
	var all []reuse.Read
	for pair := range strings.SplitSeq(pairs, ",") {
		question, answer, found := strings.Cut(pair, "=")
		if !found {
			return nil, fmt.Errorf("the pair %q is not a question and its answer", pair)
		}
		kind, name, err := readTwo(question, "_")
		if err != nil {
			return nil, err
		}
		read := reuse.Read{Question: reuse.Question{Kind: kind, Name: name}, Answer: reuse.Answer{Absent: true}}
		if answer != "absent" {
			hash, tagged := strings.CutPrefix(answer, "#")
			if !tagged {
				return nil, fmt.Errorf("the answer %q is neither absent nor a tagged hash", answer)
			}
			if hash, err = readField(hash); err != nil {
				return nil, err
			}
			read.Answer = reuse.Answer{Hash: hash}
		}
		all = append(all, read)
	}
	return all, nil
}

func readTwo(joined, separator string) (string, string, error) {
	first, second, found := strings.Cut(joined, separator)
	if !found {
		return "", "", fmt.Errorf("%q holds no %q", joined, separator)
	}
	left, err := readField(first)
	if err != nil {
		return "", "", err
	}
	right, err := readField(second)
	return left, right, err
}

var letters = map[byte]byte{'p': '%', 't': '\t', 'n': '\n', 'c': ',', 'e': '=', 's': ';', 'o': ':', 'r': '~', 'u': '_'}

func readField(field string) (string, error) {
	var read strings.Builder
	for i := 0; i < len(field); i++ {
		switch c := field[i]; c {
		case '\t', '\n', ',', '=', ';', ':', '~', '_':
			return "", fmt.Errorf("the field %q holds the separator %q unescaped", field, c)
		case '%':
			i++
			if i < len(field) && field[i] == 'b' && i+2 < len(field) {
				raw, err := hex.DecodeString(field[i+1 : i+3])
				if err != nil {
					return "", fmt.Errorf("the field %q holds a byte that does not read: %w", field, err)
				}
				read.Write(raw)
				i += 2
				continue
			}
			if i >= len(field) || letters[field[i]] == 0 {
				return "", fmt.Errorf("the field %q holds an escape of nothing", field)
			}
			read.WriteByte(letters[field[i]])
		default:
			read.WriteByte(c)
		}
	}
	return read.String(), nil
}

// matches holds a line's input to the request it stands for: the world is the request's own, and
// the records are every record of the request that no rule outside the proof leaves out, in the
// order the request holds them. It states those rules once more, by themselves, so a renderer that
// leaves out a record it should have sent is refused here whatever the two sides then decide.
func (w *Walker) matches(input lineInput, req reuse.Request) error {
	world := worldOf(req)
	if len(input.world) != len(world) {
		return fmt.Errorf("the line answers %d questions, the request %d", len(input.world), len(world))
	}
	for q, answer := range world {
		if sent, named := input.world[q]; !named || !sameAnswer(sent, answer) {
			return fmt.Errorf("the line answers %+v with %+v, the request with %+v", q, sent, answer)
		}
	}
	readable, at := w.readable(req), 0
	for i, rec := range req.Records.Records() {
		if !readable || w.leftOut(req, rec) {
			continue
		}
		if at >= len(input.records) || !sameLineRecord(input.records[at], rec) {
			return fmt.Errorf("the line holds %d records, and not the one the request holds at place %d in turn: %+v", len(input.records), i, rec)
		}
		at++
	}
	if at != len(input.records) {
		return fmt.Errorf("the line holds %d records, the request gives the proved rule %d", len(input.records), at)
	}
	class := w.Class(req)
	if !slices.Contains([]string{classReused, classDiffers, classIncomplete}, class) {
		class = NoRecordSent
	}
	if input.class != class {
		return fmt.Errorf("the line is of the class %q, its request of %q", input.class, class)
	}
	return nil
}

func (w *Walker) leftOut(req reuse.Request, rec reuse.Record) bool {
	if !sameUnit(rec.Unit, req.Unit) || !slices.Contains(trustedBy(req.Trust), rec.Writer) {
		return true
	}
	if _, withdrawn := req.Invalid[rec.ID]; withdrawn {
		return true
	}
	return testPass(rec) && !w.insideLimit(req.Freshness)
}

func sameLineRecord(sent lineRecord, rec reuse.Record) bool {
	return sent.complete == rec.Complete && sent.result == rec.Result &&
		slices.EqualFunc(sent.reads, rec.Reads, func(a, b reuse.Read) bool {
			return a.Question == b.Question && sameAnswer(a.Answer, b.Answer)
		})
}

func classSent(input lineInput) string {
	class := classIncomplete
	for _, rec := range input.records {
		moved := slices.ContainsFunc(rec.reads, func(read reuse.Read) bool {
			now, named := input.world[read.Question]
			if !named {
				now = reuse.Answer{Absent: true}
			}
			return !sameAnswer(now, read.Answer)
		})
		switch {
		case rec.complete && !moved:
			return classReused
		case rec.complete:
			class = classDiffers
		}
	}
	return class
}
