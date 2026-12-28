package eventidtest

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"

	pganalyze "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	pgparser "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"
)

type pgParser interface {
	sql(input string) (string, error)
	plpgsql(input string) (string, error)
	scan(input string) (*pganalyze.ScanResult, error)
}

const parserHelperRunfile = "_main/packages/envoy/internal/dispatch/eventidtest/pgqueryhelper/pgqueryhelper_/pgqueryhelper"

var theParser = sync.OnceValue(func() pgParser {
	path := parserHelperPath()
	if path == "" {
		log.Print("eventidtest: not under Bazel, so PostgreSQL's parser runs in this process, under this binary's race detector if it has one")
		return inProcessParser{}
	}
	helper, err := startParserHelper(path)
	if err != nil {
		log.Fatalf("eventidtest: start PostgreSQL's parser helper: %v", err)
	}
	if os.Getenv("EVENTIDTEST_PARSER_DIFFERENTIAL") != "" {
		log.Print("eventidtest: every parse runs in the helper and in this process, and any difference stops the process")
		return &differentialParser{helper: helper}
	}
	return helper
})

func parserHelperPath() string {
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		return ""
	}
	return filepath.Join(root, parserHelperRunfile)
}

type inProcessParser struct{}

func (inProcessParser) sql(input string) (string, error) { return pgparser.ParseToJSON(input) }

func (inProcessParser) plpgsql(input string) (string, error) {
	return pgparser.ParsePlPgSqlToJSON(input)
}

func (inProcessParser) scan(input string) (*pganalyze.ScanResult, error) { return pgquery.Scan(input) }

type parserHelper struct {
	command   *exec.Cmd
	stdin     io.Closer
	writing   sync.Mutex
	questions *bufio.Writer
	mu        sync.Mutex
	asked     uint64
	waiting   map[uint64]chan helperAnswer
	stopping  bool
}

type helperAnswer struct {
	kind byte
	body []byte
}

func startParserHelper(path string, env ...string) (*parserHelper, error) {
	command := exec.Command(path)
	if len(env) > 0 {
		command.Env = append(os.Environ(), env...)
	}
	command.Stderr = os.Stderr
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	helper := &parserHelper{command: command, stdin: stdin, questions: bufio.NewWriterSize(stdin, 1<<20), waiting: map[uint64]chan helperAnswer{}}
	go helper.readAnswers(bufio.NewReaderSize(stdout, 1<<20))
	return helper, nil
}

func (h *parserHelper) stop() error {
	h.mu.Lock()
	h.stopping = true
	h.mu.Unlock()
	h.writing.Lock()
	defer h.writing.Unlock()
	if err := h.stdin.Close(); err != nil {
		return err
	}
	return h.command.Wait()
}

func (h *parserHelper) readAnswers(answers io.Reader) {
	for {
		var header [13]byte
		_, err := io.ReadFull(answers, header[:])
		answer := helperAnswer{kind: header[8], body: make([]byte, binary.BigEndian.Uint32(header[9:]))}
		if err == nil {
			_, err = io.ReadFull(answers, answer.body)
		}
		id := binary.BigEndian.Uint64(header[:8])
		h.mu.Lock()
		stopping := h.stopping
		reply, asked := h.waiting[id]
		delete(h.waiting, id)
		h.mu.Unlock()
		switch {
		case err != nil && stopping:
			return
		case err != nil:
			log.Fatalf("eventidtest: PostgreSQL's parser helper stopped answering: %v", err)
		case !asked:
			log.Fatalf("eventidtest: PostgreSQL's parser helper answered question %d, which was not asked", id)
		}
		reply <- answer
	}
}

func (h *parserHelper) ask(op byte, input string) helperAnswer {
	reply := make(chan helperAnswer, 1)
	h.mu.Lock()
	h.asked++
	id := h.asked
	h.waiting[id] = reply
	h.mu.Unlock()
	var header [13]byte
	binary.BigEndian.PutUint64(header[:8], id)
	header[8] = op
	binary.BigEndian.PutUint32(header[9:], uint32(len(input)))
	h.writing.Lock()
	_, err := h.questions.Write(header[:])
	if err == nil {
		_, err = h.questions.WriteString(input)
	}
	if err == nil {
		err = h.questions.Flush()
	}
	h.writing.Unlock()
	if err != nil {
		log.Fatalf("eventidtest: ask PostgreSQL's parser helper: %v", err)
	}
	return <-reply
}

func (h *parserHelper) answer(op, want byte, input string) ([]byte, error) {
	answer := h.ask(op, input)
	switch answer.kind {
	case want:
		return answer.body, nil
	case 'e':
		parseError := &pgparser.Error{}
		if err := gob.NewDecoder(bytes.NewReader(answer.body)).Decode(parseError); err != nil {
			log.Fatalf("eventidtest: PostgreSQL's parser helper sent an unreadable parse error %q: %v", answer.body, err)
		}
		return nil, parseError
	case 'f':
		return nil, errors.New(string(answer.body))
	case 'p':
		panic(string(answer.body))
	}
	log.Fatalf("eventidtest: PostgreSQL's parser helper answered operation %q with kind %q, not %q", op, answer.kind, want)
	return nil, nil
}

func (h *parserHelper) sql(input string) (string, error) {
	tree, err := h.answer('s', 't', input)
	return string(tree), err
}

func (h *parserHelper) plpgsql(input string) (string, error) {
	tree, err := h.answer('p', 't', input)
	return string(tree), err
}

func (h *parserHelper) scan(input string) (*pganalyze.ScanResult, error) {
	encoded, err := h.answer('c', 'c', input)
	if err != nil {
		return nil, err
	}
	result := &pganalyze.ScanResult{}
	return result, proto.Unmarshal(encoded, result)
}

type differentialParser struct {
	helper   *parserHelper
	compared atomic.Int64
}

type parseOutcome struct {
	tree     string
	scan     *pganalyze.ScanResult
	err      error
	panicked bool
	value    any
}

func outcomeOf(parse func() (string, *pganalyze.ScanResult, error)) (outcome parseOutcome) {
	defer func() {
		if value := recover(); value != nil {
			outcome.panicked, outcome.value = true, value
		}
	}()
	outcome.tree, outcome.scan, outcome.err = parse()
	return outcome
}

func (o parseOutcome) String() string {
	return fmt.Sprintf("tree %q, scan %v, error %#v, panicked %v %v", o.tree, o.scan, o.err, o.panicked, o.value)
}

func sameOutcome(left, right parseOutcome) bool {
	return left.tree == right.tree && proto.Equal(left.scan, right.scan) && left.panicked == right.panicked &&
		fmt.Sprint(left.value) == fmt.Sprint(right.value) && fmt.Sprintf("%#v", left.err) == fmt.Sprintf("%#v", right.err) &&
		fmt.Sprintf("%T", left.err) == fmt.Sprintf("%T", right.err)
}

func (d *differentialParser) compare(op, input string, helper, local func() (string, *pganalyze.ScanResult, error)) parseOutcome {
	inHelper, inProcess := outcomeOf(helper), outcomeOf(local)
	if !sameOutcome(inHelper, inProcess) {
		log.Fatalf("eventidtest: PostgreSQL's parser helper and this process differ on %s of %.300q:\nhelper:  %.2000s\nprocess: %.2000s",
			op, input, inHelper, inProcess)
	}
	if n := d.compared.Add(1); n%500 == 0 {
		log.Printf("eventidtest: %d parses compared, all the same", n)
	}
	if inHelper.panicked {
		panic(inHelper.value)
	}
	return inHelper
}

func (d *differentialParser) sql(input string) (string, error) {
	outcome := d.compare("sql", input, func() (string, *pganalyze.ScanResult, error) {
		tree, err := d.helper.sql(input)
		return tree, nil, err
	}, func() (string, *pganalyze.ScanResult, error) {
		tree, err := inProcessParser{}.sql(input)
		return tree, nil, err
	})
	return outcome.tree, outcome.err
}

func (d *differentialParser) plpgsql(input string) (string, error) {
	outcome := d.compare("plpgsql", input, func() (string, *pganalyze.ScanResult, error) {
		tree, err := d.helper.plpgsql(input)
		return tree, nil, err
	}, func() (string, *pganalyze.ScanResult, error) {
		tree, err := inProcessParser{}.plpgsql(input)
		return tree, nil, err
	})
	return outcome.tree, outcome.err
}

func (d *differentialParser) scan(input string) (*pganalyze.ScanResult, error) {
	outcome := d.compare("scan", input, func() (string, *pganalyze.ScanResult, error) {
		result, err := d.helper.scan(input)
		return "", result, err
	}, func() (string, *pganalyze.ScanResult, error) {
		result, err := inProcessParser{}.scan(input)
		return "", result, err
	})
	return outcome.scan, outcome.err
}
