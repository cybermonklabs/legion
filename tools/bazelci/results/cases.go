package results

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// A case's status in its report.
const (
	CasePassed  = "passed"
	CaseFailed  = "failed"
	CaseError   = "error"
	CaseSkipped = "skipped"
)

// The retries a Playwright report (with includeRetries) gives a case: a failed or thrown try that a
// later try of the case passed (flaky), and a failed or thrown try after the first (rerun).
var retryElements = map[string]bool{"flakyFailure": true, "flakyError": true, "rerunFailure": true, "rerunError": true}

// Case is one testcase of a JUnit report: rules_go's test.xml, Bun's --reporter=junit and
// Playwright's junit reporter write this form.
type Case struct {
	// File is the testcase's own file attribute, which Bun writes: two of its cases with one
	// classname and name in two files are two cases.
	File      string `json:"file,omitempty"`
	Classname string `json:"classname"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	// TimeSeconds is the case's time attribute.
	TimeSeconds float64 `json:"time_s"`
	// Retries are the element names of the case's failed tries inside the one test action, in
	// order: flakyFailure, flakyError, rerunFailure or rerunError.
	Retries []string `json:"retries,omitempty"`
}

// CaseID is what tells a case apart inside its row.
type CaseID struct {
	File      string `json:"file,omitempty"`
	Classname string `json:"classname"`
	Name      string `json:"name"`
}

// ID is the case's identity inside its row.
func (c Case) ID() CaseID { return CaseID{File: c.File, Classname: c.Classname, Name: c.Name} }

// Passed says the case's last try passed.
func (c Case) Passed() bool { return c.Status == CasePassed }

// FailedOnce says a try of the case failed or threw: the case failed, erred, or holds a retry.
func (c Case) FailedOnce() bool {
	return c.Status == CaseFailed || c.Status == CaseError || len(c.Retries) > 0
}

// ParseJUnit reads every testcase of a JUnit report, at any depth of testsuites. A report that is
// not whole XML, or holds no testsuites or testsuite root, is refused.
func ParseJUnit(data []byte) ([]Case, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []Case
	root := ""
	var current *Case
	depth, caseDepth := 0, 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the report is no whole XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if root == "" {
				root = t.Name.Local
				if root != "testsuites" && root != "testsuite" {
					return nil, fmt.Errorf("the report's root is <%s>, not <testsuites> or <testsuite>", root)
				}
			}
			switch {
			case t.Name.Local == "testcase" && current == nil:
				c := Case{Status: CasePassed}
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "file":
						c.File = a.Value
					case "classname":
						c.Classname = a.Value
					case "name":
						c.Name = a.Value
					case "time":
						if c.TimeSeconds, err = strconv.ParseFloat(a.Value, 64); err != nil {
							return nil, fmt.Errorf("testcase %q: time %q is no number", c.Name, a.Value)
						}
					}
				}
				current, caseDepth = &c, depth
			case current != nil && depth == caseDepth+1:
				switch name := t.Name.Local; {
				case name == "failure":
					current.Status = CaseFailed
				case name == "error" && current.Status != CaseFailed:
					current.Status = CaseError
				case name == "skipped" && current.Status == CasePassed:
					current.Status = CaseSkipped
				case retryElements[name]:
					current.Retries = append(current.Retries, name)
				}
			}
		case xml.EndElement:
			if current != nil && depth == caseDepth {
				out = append(out, *current)
				current = nil
			}
			depth--
		}
	}
	if root == "" || depth != 0 {
		return nil, errors.New("the report is no whole JUnit report")
	}
	return out, nil
}
