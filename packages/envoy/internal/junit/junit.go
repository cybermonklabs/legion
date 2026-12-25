// Package junit reads Bazel test.xml reports.
package junit

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Case is one result from a JUnit testcase element.
type Case struct {
	Name   string
	Class  string
	Status string
}

// Parse reads the cases in a single JUnit suite or suite list.
func Parse(raw []byte) ([]Case, error) {
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	var cases []Case
	var parents []string
	root := false
	for {
		token, err := nextToken(decoder)
		if err == io.EOF && root && len(parents) == 0 {
			return cases, nil
		}
		if err != nil {
			return nil, fmt.Errorf("unreadable JUnit: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			if len(parents) == 0 {
				if root || element.Name.Local != "testsuite" && element.Name.Local != "testsuites" {
					return nil, errors.New("the report must contain one JUnit suite or suite list")
				}
				root = true
			}
			if element.Name.Local != "testcase" {
				parents = append(parents, element.Name.Local)
				continue
			}
			if parents[len(parents)-1] != "testsuite" {
				return nil, errors.New("the report contains a JUnit testcase outside a suite")
			}
			c, err := readCase(decoder, element)
			if err != nil {
				return nil, err
			}
			cases = append(cases, c)
		case xml.EndElement:
			parents = parents[:len(parents)-1]
		case xml.CharData:
			if len(parents) == 0 && len(bytes.TrimSpace(element)) > 0 {
				return nil, errors.New("the report contains text outside the JUnit suite")
			}
		}
	}
}

func nextToken(decoder *xml.Decoder) (xml.Token, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	// encoding/xml does not apply DTD attribute defaults. Reject directives so no
	// outcome can be supplied outside the attributes that this reader observes.
	if _, ok := token.(xml.Directive); ok {
		return nil, errors.New("JUnit XML directives, including DOCTYPE, are unsupported")
	}
	if start, ok := token.(xml.StartElement); ok {
		seen := make(map[xml.Name]bool, len(start.Attr))
		for _, attr := range start.Attr {
			if seen[attr.Name] {
				return nil, fmt.Errorf("<%s> repeats attribute %q", start.Name.Local, attr.Name.Local)
			}
			seen[attr.Name] = true
			if namespaceDeclaration(attr.Name) && (attr.Value == "xmlns" || attr.Value == "http://www.w3.org/2000/xmlns/") {
				return nil, errors.New("the report binds a reserved namespace declaration name")
			}
		}
	}
	return token, nil
}

func namespaceDeclaration(name xml.Name) bool {
	return name.Space == "xmlns" || name == (xml.Name{Local: "xmlns"})
}

// suppression reports whether an outcome attribute says the case did not run.
// A present outcome must be supported before it can contribute to a pass.
func suppression(attr xml.Attr) (bool, error) {
	field := strings.ToLower(attr.Name.Local)
	switch field {
	case "status", "result":
	default:
		return false, nil
	}
	value := attr.Value
	switch {
	case field == "status" && value == "run", field == "result" && value == "completed":
		return false, nil
	case field == "status" && value == "notrun", field == "result" && (value == "suppressed" || value == "skipped"):
		return true, nil
	default:
		return false, fmt.Errorf("unrecognised JUnit outcome %s=%q", field, value)
	}
}

func readCase(decoder *xml.Decoder, start xml.StartElement) (Case, error) {
	var c Case
	var failed, skipped bool
	for _, attr := range start.Attr {
		if namespaceDeclaration(attr.Name) {
			continue
		}
		switch attr.Name {
		case xml.Name{Local: "name"}:
			c.Name = attr.Value
		case xml.Name{Local: "classname"}:
			c.Class = attr.Value
		default:
			suppressed, err := suppression(attr)
			if err != nil {
				return Case{}, err
			}
			skipped = skipped || suppressed
		}
	}
	if c.Name == "" {
		return Case{}, errors.New("the report contains a JUnit testcase without a name")
	}
	for depth := 1; depth > 0; {
		token, err := nextToken(decoder)
		if err != nil {
			return Case{}, fmt.Errorf("unreadable JUnit testcase: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			if element.Name.Local == "testcase" {
				return Case{}, errors.New("the report contains a nested JUnit testcase")
			}
			if depth == 1 {
				failed = failed || element.Name.Local == "failure" || element.Name.Local == "error"
				skipped = skipped || element.Name.Local == "skipped"
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
	switch {
	case failed:
		c.Status = "FAILED"
	case skipped:
		c.Status = "SKIPPED"
	default:
		c.Status = "PASSED"
	}
	return c, nil
}
