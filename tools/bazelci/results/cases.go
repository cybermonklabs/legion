package results

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
)

const (
	CasePassed  = "passed"
	CaseFailed  = "failed"
	CaseError   = "error"
	CaseSkipped = "skipped"
)

var retryElements = map[string]bool{"flakyFailure": true, "flakyError": true, "rerunFailure": true, "rerunError": true}

type Case struct {
	File        string   `json:"file,omitempty"`
	Classname   string   `json:"classname"`
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	TimeSeconds float64  `json:"time_s"`
	Retries     []string `json:"retries,omitempty"`
}

type CaseID struct {
	File      string `json:"file,omitempty"`
	Classname string `json:"classname"`
	Name      string `json:"name"`
}

func (c Case) ID() CaseID { return CaseID{File: c.File, Classname: c.Classname, Name: c.Name} }

func (c Case) Passed() bool { return c.Status == CasePassed }

func (c Case) FailedOnce() bool {
	return c.Status == CaseFailed || c.Status == CaseError || len(c.Retries) > 0
}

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
