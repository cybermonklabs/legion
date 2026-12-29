package pmdoc

import (
	"regexp"
	"strings"
)

// AttributeReadRule states which readers receive a stored block attribute.
type AttributeReadRule uint8

const (
	AttributeServed AttributeReadRule = iota
	AttributeReaderScoped
	AttributeNotServed
)

// BlockAttributeReadRule is independent of a reader and of a document's version.
func BlockAttributeReadRule(blockType, name string) AttributeReadRule {
	if blockType == "plan_task" && (name == "needs" || name == "issue") {
		return AttributeReaderScoped
	}
	attributes, known := BlockTypeAttributes(blockType)
	attribute, declared := attributes.Lookup(name)
	if known && declared && (!attribute.InMarkdown() || TypeWaitsOnPerson(blockType) && attribute.Server) {
		return AttributeNotServed
	}
	return AttributeServed
}

var unservedOpening = regexp.MustCompile(`^[\t >]*(?:(?:[-+*]|[0-9]{1,9}[.)])[\t >]+)*:{3,}([A-Za-z0-9_-]+)\{.*\}[\t \r]*$`)
var unservedAttribute = regexp.MustCompile(`([\t {])([A-Za-z0-9_-]+)[\t ]*=[\t ]*"[^"]*"|("[^"]*")`)

// WithoutUnservedAttributes removes attribute values before any text is cut into windows.
func WithoutUnservedAttributes(markdown string) string {
	if !strings.Contains(markdown, ":::") {
		return markdown
	}
	var result strings.Builder
	last := 0
	for offset := 0; offset < len(markdown); {
		end := len(markdown)
		if next := strings.IndexByte(markdown[offset:], '\n'); next >= 0 {
			end = offset + next
		}
		line := markdown[offset:end]
		if opening := unservedOpening.FindStringSubmatch(line); opening != nil {
			for _, match := range unservedAttribute.FindAllStringSubmatchIndex(line, -1) {
				if match[4] < 0 || BlockAttributeReadRule(opening[1], line[match[4]:match[5]]) == AttributeServed {
					continue
				}
				stop := offset + match[2] + len(line[match[2]:match[3]])
				result.WriteString(markdown[last:stop])
				last = offset + match[1]
			}
		}
		offset = end + 1
	}
	if last == 0 {
		return markdown
	}
	result.WriteString(markdown[last:])
	return result.String()
}
