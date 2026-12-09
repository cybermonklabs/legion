package main

import (
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// These are parser facts, not class-policy verdicts. The source remains the raw
// schema-1 class_table string; Conftest receives these facts through --data.
type censusMarkdownFacts struct {
	Schema       int               `json:"schema"`
	SourceSHA256 string            `json:"source_sha256"`
	HeadingFound bool              `json:"heading_found"`
	TableFound   bool              `json:"table_found"`
	Rows         []censusClassCell `json:"rows"`
}

type censusClassCell struct {
	Nodes []string `json:"nodes"`
	Text  string   `json:"text"`
}

func censusMarkdown(source []byte) censusMarkdownFacts {
	facts := censusMarkdownFacts{Schema: schema, SourceSHA256: digest(source), Rows: []censusClassCell{}}
	markdown := goldmark.New(goldmark.WithExtensions(extension.Table))
	document := markdown.Parser().Parse(text.NewReader(source))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Heading:
			if facts.HeadingFound {
				return ast.WalkStop, nil
			}
			facts.HeadingFound = string(node.Text(source)) == "File classes"
			return ast.WalkSkipChildren, nil
		case *extensionast.Table:
			if !facts.HeadingFound {
				return ast.WalkSkipChildren, nil
			}
			facts.TableFound = true
			for row := node.FirstChild(); row != nil; row = row.NextSibling() {
				if _, body := row.(*extensionast.TableRow); !body {
					continue
				}
				value := censusClassCell{Nodes: []string{}}
				if cell := row.FirstChild(); cell != nil {
					value.Text = string(cell.Text(source))
					for child := cell.FirstChild(); child != nil; child = child.NextSibling() {
						value.Nodes = append(value.Nodes, child.Kind().String())
					}
				}
				facts.Rows = append(facts.Rows, value)
			}
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return facts
}
