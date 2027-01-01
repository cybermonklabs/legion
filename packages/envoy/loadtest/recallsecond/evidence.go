// Package recallsecond computes the verdict of the recall check a second time, from the evidence that the check wrote and
// the words of its guide. It takes nothing from the check's own evaluation but the results that it compares with its own.
package recallsecond

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type rowID struct {
	Project string `json:"project"`
	ID      string `json:"id"`
}

type foundRow struct {
	rowID
	Distance float64 `json:"distance"`
}

type slice struct {
	Copies          int64  `json:"copies"`
	Pass            string `json:"pass"`
	Count           int64  `json:"count"`
	T               int64  `json:"t"`
	Path            string `json:"path"`
	Completed       bool   `json:"completed"`
	Ready           bool   `json:"ready"`
	Admitted        bool   `json:"admitted"`
	AllowanceNS     int64  `json:"allowance_ns"`
	ElapsedNS       int64  `json:"elapsed_ns"`
	PassAllowanceNS int64  `json:"pass_allowance_ns"`
	PreparationNS   int64  `json:"preparation_ns"`
}

type answer struct {
	Rows    []foundRow `json:"rows"`
	Slices  []slice    `json:"slices"`
	Causes  []string   `json:"causes"`
	Seconds float64    `json:"seconds"`
	Error   string     `json:"error"`
	PlansOK bool       `json:"plans_ok"`
	Found   bool       `json:"found"`
}

func (a answer) marked() bool { return slices.Contains(a.Causes, "filter_budget") }

func (a answer) walk() []rowID {
	ids := make([]rowID, len(a.Rows))
	for i, row := range a.Rows {
		ids[i] = row.rowID
	}
	return ids
}

type formKey struct{ kind, name, form string }

func (k formKey) base() string { return strings.TrimSuffix(k.name, "_t") }

func (k formKey) filter() string {
	if k.base() == "written" {
		return "updated_since"
	}
	return k.base()
}

type controlStep struct {
	name string
	l, d int
	runs map[int]answer
}

type diagnosis struct {
	query  int
	proven bool
}

type checkForm struct {
	Verdict, Reason                    string
	Judged                             int
	Mean, Low, ControlMean, ControlLow float64
	ControlL, ControlD                 int
}

type form struct {
	formKey
	planned   int
	offPlan   bool
	counted   map[int]answer
	exact     []answer
	steps     []controlStep
	diagnosis *diagnosis
	check     *checkForm
}

type kindQueries struct {
	picks []int
	late  int64
}

type evidence struct {
	version string
	kinds   map[string]*kindQueries
	forms   []*form
	byKey   map[formKey]*form
	exacts  []*form
	checked int
	proven  map[formKey]bool
}

// Unusable says why evidence gives no second verdict: a fixed code, and the line where one line is the cause.
type Unusable struct {
	Reason string
	Line   int
}

func (u *Unusable) Error() string {
	if u.Line == 0 {
		return "the evidence gives no verdict: " + u.Reason
	}
	return fmt.Sprintf("the evidence gives no verdict: %s in line %d", u.Reason, u.Line)
}

var (
	kindNames   = []string{"issue", "ask_part", "message_block", "document_block", "comment_block"}
	filterCases = []string{"status", "author", "written"}
	caseNames   = []string{"none", "status", "author", "written", "status_t", "author_t", "written_t"}
	formNames   = []string{"every", "one"}
	otherRows   = []string{"snapshot", "owner_read", "unready_graphs", "cancellation", "manifest"}
	unitKinds   = map[string]string{"issue": "issue", "ask": "ask_part", "message": "message_block", "document": "document_block", "comment": "comment_block"}
	countedUnit = regexp.MustCompile(`^([a-z]+)_([a-z_]+)_(every|one)_([0-9]+)$`)
)

func (e *evidence) form(key formKey) (*form, error) {
	if f := e.byKey[key]; f != nil {
		return f, nil
	}
	if !slices.Contains(kindNames, key.kind) || !slices.Contains(caseNames, key.name) || !slices.Contains(formNames, key.form) {
		return nil, errors.New("an unknown kind, case or form")
	}
	f := &form{formKey: key, counted: map[int]answer{}}
	e.byKey[key] = f
	e.forms = append(e.forms, f)
	return f, nil
}

func readEvidence(path string) (*evidence, error) {
	e := &evidence{kinds: map[string]*kindQueries{}, byKey: map[formKey]*form{}, proven: map[formKey]bool{}}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReaderSize(file, 1<<20)
	var line []byte
	for number := 1; ; number++ {
		line = line[:0]
		for {
			part, err := reader.ReadSlice('\n')
			line = append(line, part...)
			if err == nil {
				break
			}
			if errors.Is(err, io.EOF) {
				switch {
				case len(line) > 0:
					return e, &Unusable{"line_cut", number}
				case number == 1:
					return e, &Unusable{"no_rows", 0}
				}
				return e, nil
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				return nil, err
			}
		}
		var head struct{ Kind string }
		if json.Unmarshal(line, &head) != nil {
			return e, &Unusable{"line_unreadable", number}
		}
		if (number == 1) != (head.Kind == "identity") {
			return e, &Unusable{"identity_not_first", number}
		}
		if err := e.add(head.Kind, line); err != nil {
			return e, &Unusable{"row_unusable", number}
		}
	}
}

func value[T any](line []byte) (T, error) {
	var row struct{ Value *T }
	err := json.Unmarshal(line, &row)
	if err == nil && row.Value == nil {
		err = errors.New("a row without a value")
	}
	if err != nil {
		var none T
		return none, err
	}
	return *row.Value, nil
}

type formRow struct{ Kind, Case, Form string }

func (r formRow) key() formKey { return formKey{r.Kind, r.Case, r.Form} }

func (e *evidence) add(kind string, line []byte) error {
	switch kind {
	case "identity":
		v, err := value[struct{ Version string }](line)
		e.version = v.Version
		return err
	case "queries":
		return e.addQueries(line)
	case "no_value":
		v, err := value[struct {
			Kind, Filter string
			Incomplete   *bool `json:"proof_incomplete"`
		}](line)
		if err == nil && v.Incomplete == nil {
			err = errors.New("a filter without its proof")
		}
		if err == nil {
			e.proven[formKey{kind: v.Kind, name: v.Filter}] = !*v.Incomplete
		}
		return err
	case "counted", "control":
		return e.addSearch(kind, line)
	case "exact":
		v, err := value[struct {
			formRow
			Exact []answer
		}](line)
		if err != nil {
			return err
		}
		f, err := e.form(v.key())
		if err != nil || f.exact != nil {
			return errors.Join(err, errors.New("a second or unknown reference"))
		}
		f.exact = append([]answer{}, v.Exact...)
		e.exacts = append(e.exacts, f)
		return nil
	case "plan":
		v, err := value[struct {
			formRow
			OK bool
		}](line)
		if err != nil {
			return err
		}
		f, err := e.form(v.key())
		if err == nil {
			f.offPlan = f.offPlan || !v.OK
		}
		return err
	case "diagnostic":
		return e.addDiagnosis(line)
	case "form":
		return e.addCheckForm(line)
	case "unit":
		return e.addUnit(line)
	}
	if !slices.Contains(otherRows, kind) {
		return errors.New("an unknown kind of row")
	}
	return nil
}

func (e *evidence) addQueries(line []byte) error {
	v, err := value[struct {
		Kind    string
		Queries []struct{ Pick int }
		Late    *int64 `json:"cut_after"`
	}](line)
	if err != nil {
		return err
	}
	if !slices.Contains(kindNames, v.Kind) || e.kinds[v.Kind] != nil || v.Late == nil {
		return errors.New("an unknown or second kind, or no count of late queries")
	}
	k := &kindQueries{late: *v.Late}
	for _, q := range v.Queries {
		if slices.Contains(k.picks, q.Pick) {
			return errors.New("a query twice")
		}
		k.picks = append(k.picks, q.Pick)
	}
	e.kinds[v.Kind] = k
	return nil
}

func (e *evidence) addSearch(kind string, line []byte) error {
	v, err := value[struct {
		formRow
		Name     string
		Query, L int
		D        int
		Run      *answer
	}](line)
	if err != nil {
		return err
	}
	f, err := e.form(v.key())
	if err != nil {
		return err
	}
	if v.Run == nil || e.kinds[v.Kind] == nil || !slices.Contains(e.kinds[v.Kind].picks, v.Query) {
		return errors.New("a search without an answer or of a query that was not picked")
	}
	runs := f.counted
	if kind == "control" {
		if n := len(f.steps); n == 0 || f.steps[n-1].name != v.Name {
			f.steps = append(f.steps, controlStep{v.Name, v.L, v.D, map[int]answer{}})
		}
		step := f.steps[len(f.steps)-1]
		if step.l != v.L || step.d != v.D {
			return errors.New("a step of a control with two depths")
		}
		runs = step.runs
	}
	if _, twice := runs[v.Query]; twice {
		return errors.New("a search twice")
	}
	runs[v.Query] = *v.Run
	return nil
}

func (e *evidence) addDiagnosis(line []byte) error {
	v, err := value[struct {
		Kind, Form string
		Case       struct{ Name string }
		Query      struct{ Pick int }
		Result     *struct {
			Complete    bool
			BoundStop   bool     `json:"bound_stop"`
			TimedOut    bool     `json:"timed_out"`
			GuardStop   bool     `json:"guard_stop"`
			StopReasons []string `json:"stop_reasons"`
			Marked      bool
			Missing     int
			Slices      []struct {
				OmittedRows int  `json:"omitted_rows"`
				MarkStayed  bool `json:"mark_stayed"`
			}
		}
	}](line)
	if err != nil {
		return err
	}
	f, err := e.form(formKey{v.Kind, v.Case.Name, v.Form})
	if err != nil || v.Result == nil || f.diagnosis != nil {
		return errors.Join(err, errors.New("a second diagnostic or one without a result"))
	}
	r := v.Result
	f.diagnosis = &diagnosis{v.Query.Pick, r.Complete && !r.BoundStop && !r.TimedOut && !r.GuardStop && !r.Marked && r.Missing == 0 && len(r.StopReasons) == 0}
	for _, s := range r.Slices {
		f.diagnosis.proven = f.diagnosis.proven && s.OmittedRows == 0 && !s.MarkStayed
	}
	return nil
}

func (e *evidence) addCheckForm(line []byte) error {
	v, err := value[struct {
		checkForm
		Form string
		Case struct{ Name string }
	}](line)
	if err != nil {
		return err
	}
	if e.checked == len(e.exacts) || e.exacts[e.checked].name != v.Case.Name || e.exacts[e.checked].form != v.Form {
		return errors.New("a form out of the order of the references: the row does not name its kind")
	}
	e.exacts[e.checked].check = &v.checkForm
	e.checked++
	return nil
}

func (e *evidence) addUnit(line []byte) error {
	v, err := value[struct{ ID string }](line)
	if err != nil {
		return err
	}
	part := countedUnit.FindStringSubmatch(v.ID)
	if part == nil {
		return nil
	}
	f, err := e.form(formKey{unitKinds[part[1]], part[2], part[3]})
	if err == nil {
		f.planned++
	}
	return err
}

// First is what the check itself said: its verdict, and the depths that its evidence does not hold.
type First struct {
	Verdict string
	depths  map[formKey][2]int
}

// ReadFirst reads the check's verdict from its standard output and its exit code. An exit other than 0 gives none, unless
// a form that had finished was below the floor: the guide calls that form a miss.
func ReadFirst(path string, exit int) (First, error) {
	first := First{Verdict: "none", depths: map[formKey][2]int{}}
	file, err := os.Open(path)
	if err != nil {
		return first, err
	}
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	verdicts := 0
	for lines.Scan() {
		field := strings.Split(lines.Text(), "|")
		switch {
		case field[0] == "V" && exit == 0:
			verdicts++
			if len(field) != 2 || !slices.Contains(precedence, field[1]) || verdicts > 1 {
				return first, errors.New("the check's output has a V line that is no verdict")
			}
			first.Verdict = field[1]
		case field[0] == "P" && exit != 0 && len(field) == 8 && field[7] == "1":
			first.Verdict = "miss"
		case field[0] == "K" && len(field) > 6:
			l, lErr := strconv.Atoi(field[4])
			d, dErr := strconv.Atoi(field[5])
			if lErr == nil && dErr == nil {
				first.depths[formKey{field[1], field[2], field[3]}] = [2]int{l, d}
			}
		}
	}
	return first, lines.Err()
}
