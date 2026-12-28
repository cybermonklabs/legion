// Package junit reads Bazel test.xml reports.
package junit

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Case is one result from a JUnit testcase element.
type Case struct {
	Name   string
	Class  string
	Status string
}

type elementKind uint8

const (
	unknownElement elementKind = iota
	suiteListElement
	suiteElement
	caseElement
	metadataElement
	failedElement
	skippedElement
	recoveredRetryElement
)

var elementKinds = map[string]elementKind{
	"testsuites":   suiteListElement,
	"testsuite":    suiteElement,
	"testcase":     caseElement,
	"properties":   metadataElement,
	"system-out":   metadataElement,
	"system-err":   metadataElement,
	"failure":      failedElement,
	"error":        failedElement,
	"skipped":      skippedElement,
	"disabled":     skippedElement,
	"flakyfailure": recoveredRetryElement,
	"flakyerror":   recoveredRetryElement,
	"rerunfailure": failedElement,
	"rerunerror":   failedElement,
}

// classifyElement is the sole identity check for elements interpreted as JUnit.
func classifyElement(name xml.Name, reportNamespace string) elementKind {
	if name.Space != reportNamespace {
		return unknownElement
	}
	return elementKinds[localName(name)]
}

// Parse reads the cases in a single JUnit suite or suite list.
func Parse(raw []byte) ([]Case, error) {
	decoder := xml.NewTokenDecoder(&namespaceTokens{
		raw:   xml.NewDecoder(bytes.NewReader(raw)),
		bound: make(map[string]int),
	})
	var cases []Case
	var parents []elementKind
	var root bool
	var reportNamespace string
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
				reportNamespace = element.Name.Space
			}
			kind := classifyElement(element.Name, reportNamespace)
			if len(parents) == 0 {
				if root || kind != suiteElement && kind != suiteListElement {
					return nil, errors.New("the report must contain one JUnit suite or suite list")
				}
				if reportNamespace == xmlURI || reportNamespace == xsiURI {
					return nil, fmt.Errorf("JUnit report uses reserved namespace %q", reportNamespace)
				}
				root = true
			}
			switch kind {
			case suiteElement, suiteListElement:
				if kind == suiteListElement && len(parents) != 0 {
					return nil, errors.New("JUnit <testsuites> must be the report root")
				}
				if err := validateSuiteOutcomes(element); err != nil {
					return nil, err
				}
				parents = append(parents, kind)
			case caseElement:
				if parents[len(parents)-1] != suiteElement {
					return nil, errors.New("the report contains a JUnit testcase outside a suite")
				}
				c, err := readCase(decoder, element)
				if err != nil {
					return nil, err
				}
				cases = append(cases, c)
			case metadataElement:
				if err := discardElement(decoder); err != nil {
					return nil, fmt.Errorf("unreadable JUnit <%s>: %w", element.Name.Local, err)
				}
			default:
				return nil, fmt.Errorf("unrecognised JUnit report element <%s> in namespace %q", element.Name.Local, element.Name.Space)
			}
		case xml.EndElement:
			parents = parents[:len(parents)-1]
		case xml.CharData:
			if len(parents) == 0 && len(bytes.TrimSpace(element)) > 0 {
				return nil, errors.New("the report contains text outside the JUnit suite")
			}
		}
	}
}

// discardElement checks the XML in metadata and output without interpreting its contents.
func discardElement(decoder *xml.Decoder) error {
	for depth := 1; depth > 0; {
		token, err := nextToken(decoder)
		if err != nil {
			return err
		}
		switch token.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return nil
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
		}
	}
	return token, nil
}

func localName(name xml.Name) string { return strings.ToLower(name.Local) }

func junitAttribute(element, attr xml.Name) bool {
	return !namespaceDeclaration(attr) && (attr.Space == "" || attr.Space == element.Space)
}

func rejectNil(element xml.StartElement) error {
	for _, attr := range element.Attr {
		if attr.Name != (xml.Name{Space: xsiURI, Local: "nil"}) {
			continue
		}
		switch strings.Trim(attr.Value, " \t\r\n") {
		case "false", "0":
			return nil
		case "true", "1":
			return fmt.Errorf("JUnit <%s> is nil (xsi:nil=%q)", element.Name.Local, attr.Value)
		default:
			return fmt.Errorf("JUnit <%s> has invalid xsi:nil value %q", element.Name.Local, attr.Value)
		}
	}
	return nil
}

type outcomeAttributeKind uint8

const (
	unsupportedOutcomeAttribute outcomeAttributeKind = iota
	statusAttribute
	resultAttribute
	suppressionAttribute
)

var outcomeAttributes = map[string]outcomeAttributeKind{
	"status":   statusAttribute,
	"result":   resultAttribute,
	"disabled": suppressionAttribute,
	"skipped":  suppressionAttribute,
	"outcome":  unsupportedOutcomeAttribute,
	"state":    unsupportedOutcomeAttribute,
	"executed": unsupportedOutcomeAttribute,
	"enabled":  unsupportedOutcomeAttribute,
}

func validateSuiteOutcomes(element xml.StartElement) error {
	if err := rejectNil(element); err != nil {
		return err
	}
	for _, attr := range element.Attr {
		if !junitAttribute(element.Name, attr.Name) {
			continue
		}
		field := localName(attr.Name)
		kind, outcome := outcomeAttributes[field]
		if !outcome {
			continue
		}
		if kind != suppressionAttribute {
			return fmt.Errorf("JUnit <%s> has a testcase outcome attribute %q", element.Name.Local, field)
		}
		// Suites use these names for counts. Their values do not apply to individual cases.
		if _, err := strconv.ParseUint(attr.Value, 10, 64); err != nil {
			return fmt.Errorf("JUnit <%s> has an invalid %s count %q", element.Name.Local, field, attr.Value)
		}
	}
	return nil
}

// suppression reports whether a supported testcase attribute says the case did
// not run. An unknown JUnit attribute or outcome value leaves the testcase unreadable.
func suppression(field, value string) (bool, error) {
	kind := outcomeAttributes[field]
	if kind == unsupportedOutcomeAttribute {
		switch field {
		case "name", "classname", "file", "line", "time", "duration", "timestamp", "group",
			"assertions", "type_param", "value_param", "note":
			return false, nil
		default:
			return false, fmt.Errorf("unrecognised JUnit testcase attribute %q", field)
		}
	}
	switch {
	case kind == statusAttribute && value == "run", kind == resultAttribute && value == "completed",
		kind == suppressionAttribute && (value == "false" || value == "0"):
		return false, nil
	case kind == statusAttribute && value == "notrun", kind == resultAttribute && (value == "suppressed" || value == "skipped"),
		kind == suppressionAttribute && (value == "true" || value == "1"):
		return true, nil
	default:
		return false, fmt.Errorf("unrecognised JUnit outcome %s=%q", field, value)
	}
}

func readCase(decoder *xml.Decoder, start xml.StartElement) (Case, error) {
	if err := rejectNil(start); err != nil {
		return Case{}, err
	}
	var c Case
	var failed, skipped bool
	seenIdentity := make(map[string]bool, 2)
	for _, attr := range start.Attr {
		field := localName(attr.Name)
		if !junitAttribute(start.Name, attr.Name) {
			// Test runners may qualify status or result. Namespace declarations are
			// bindings, and foreign identity attributes cannot name a testcase.
			if namespaceDeclaration(attr.Name) || (field != "status" && field != "result") {
				continue
			}
		}
		name := attr.Name.Local
		switch name {
		case "name", "classname":
			if seenIdentity[name] {
				return Case{}, fmt.Errorf("<%s> repeats attribute %q", start.Name.Local, name)
			}
			seenIdentity[name] = true
			if name == "name" {
				c.Name = attr.Value
			} else {
				c.Class = attr.Value
			}
		default:
			suppressed, err := suppression(field, attr.Value)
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
			if depth == 1 {
				kind := classifyElement(element.Name, start.Name.Space)
				if kind == unknownElement && localName(element.Name) == "failure" {
					kind = failedElement
				}
				switch kind {
				case caseElement:
					return Case{}, errors.New("the report contains a nested JUnit testcase")
				case failedElement:
					failed = true
				case skippedElement:
					skipped = true
				case metadataElement, recoveredRetryElement:
					// Metadata and earlier failures before a pass do not set the outcome.
				default:
					return Case{}, fmt.Errorf("unrecognised JUnit testcase child <%s> in namespace %q", element.Name.Local, element.Name.Space)
				}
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
