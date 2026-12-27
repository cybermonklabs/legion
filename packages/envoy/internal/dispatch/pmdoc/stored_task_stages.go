package pmdoc

import (
	"fmt"
	"slices"

	"github.com/yuin/goldmark/ast"
)

type storedReadStage uint8

const (
	storedStructureStage storedReadStage = iota + 1
	storedRefusalStage
	storedConversionStage
	storedValidationStage
	storedDocumentStage
)

type storedNodeStage struct {
	start   int
	stage   storedReadStage
	refusal error
}

type storedStageRead struct {
	global  bool
	offsets markdownOffsets
	nodes   []storedNodeStage
}

type storedHolderStage struct {
	block   int32
	line    int
	stage   storedReadStage
	refusal error
}

type storedTaskStages struct {
	global  error
	holders []storedHolderStage
}

func (r *storedStageRead) captureRefused(m *compiledManifest, root ast.Node, source []byte, firstLine, rest int, offsets markdownOffsets, front *Node, labels map[int]string) {
	r.global, r.offsets = false, offsets
	if front != nil {
		if fact := m.storedNodeValidation(front, 0); fact.refusal != nil {
			r.nodes = append(r.nodes, fact)
		}
	}
	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		fact := storedNodeStage{start: sourceStart(node)}
		if fact.start >= 0 {
			fact.start += rest
		}
		if err := m.refuseBlocks(node, source, firstLine); err != nil {
			fact.stage, fact.refusal = storedRefusalStage, err
		} else if parsed, err := m.parseBlock(node, source, labels, 1); err != nil {
			fact.stage, fact.refusal = storedConversionStage, err
		} else {
			fact = m.storedNodeValidation(parsed, fact.start)
		}
		if fact.refusal != nil {
			r.nodes = append(r.nodes, fact)
		}
	}
}

func (m *compiledManifest) storedNodeValidation(node *Node, start int) storedNodeStage {
	fact := storedNodeStage{start: start}
	sortNodeMarks(node)
	if err := m.validateNode(node, 1); err != nil {
		fact.stage, fact.refusal = storedValidationStage, err
		return fact
	}
	if m.contentBreak(BlockContentBlocks, []*Node{node}) != "" {
		fact.stage = storedDocumentStage
		fact.refusal = m.misplacedBlock([]*Node{node})
		if fact.refusal == nil {
			fact.refusal = fmt.Errorf("%w: doc requires block children", ErrSchema)
		}
		return fact
	}
	return fact
}

func (r *storedTaskInventory) recordStages(l *Layout, markdown, normalized string, read storedStageRead, refusal error) {
	stages := &storedTaskStages{}
	r.whole.stages = stages
	if read.global {
		stages.global = refusal
		return
	}
	position := storedOffsets(markdown, normalized, 0, read.offsets)
	for _, fact := range read.nodes {
		block := 0
		if fact.start >= 0 {
			start := position(fact.start)
			block, _ = slices.BinarySearch(l.ends, uint32(start))
			block = min(block, len(l.ends)-1)
		}
		at, found := slices.BinarySearchFunc(stages.holders, int32(block), func(held storedHolderStage, target int32) int { return int(held.block - target) })
		if !found {
			stages.holders = slices.Insert(stages.holders, at, storedHolderStage{block: int32(block), stage: fact.stage, refusal: fact.refusal})
		} else if fact.stage < stages.holders[at].stage {
			stages.holders[at].stage, stages.holders[at].refusal = fact.stage, fact.refusal
		}
	}
	line, from := 1, 0
	for index := range stages.holders {
		holder := &stages.holders[index]
		start := l.start(int(holder.block))
		line += storedLineBreaks(markdown[from:start])
		holder.line = line
		from = start
	}
}

func storedLineBreaks(markdown string) int {
	lines := 0
	for index := 0; index < len(markdown); index++ {
		switch markdown[index] {
		case '\r':
			lines++
			if index+1 < len(markdown) && markdown[index+1] == '\n' {
				index++
			}
		case '\n':
			lines++
		}
	}
	return lines
}

func (c SchemaContext) readStoredHolderStage(markdown string, first bool, keys FootnoteLabelKeys, line int) storedHolderStage {
	normalized, leading, boundary, standIns := storedBlockSource(markdown, first, keys)
	read := storedStageRead{}
	reader := storedVersionReader
	reader.stages = &read
	_, err := c.manifest.parseMarkdown(reader, normalized+standIns, origin{line: line}, leading, first, "", readBackBudget(), nil)
	fact := storedHolderStage{line: line}
	if err == nil {
		return fact
	}
	if read.global {
		fact.stage, fact.refusal = storedStructureStage, err
		return fact
	}
	for _, node := range read.nodes {
		if node.start < boundary && node.refusal != nil && (fact.refusal == nil || node.stage < fact.stage) {
			fact.stage, fact.refusal = node.stage, node.refusal
		}
	}
	return fact
}

func (s *storedTaskStages) stripped(l *Layout, markdown string, context SchemaContext, changed []int) *storedTaskStages {
	if s.global != nil {
		return s
	}
	next := &storedTaskStages{holders: s.holders}
	cloned := false
	for _, index := range changed {
		at, found := slices.BinarySearchFunc(next.holders, int32(index), func(held storedHolderStage, target int32) int { return int(held.block - target) })
		if !found {
			continue
		}
		if !cloned {
			next.holders = slices.Clone(next.holders)
			cloned = true
		}
		own := markdown[l.start(index):l.ends[index]]
		fact := context.readStoredHolderStage(own, index == 0, l.footnoteKeys(), next.holders[at].line)
		fact.block = int32(index)
		if fact.refusal == nil {
			next.holders = slices.Delete(next.holders, at, at+1)
		} else {
			next.holders[at] = fact
		}
	}
	if !cloned {
		return s
	}
	return next
}

func (s *storedTaskStages) refusal() error {
	if s.global != nil {
		return s.global
	}
	var first *storedHolderStage
	for index := range s.holders {
		holder := &s.holders[index]
		if first == nil || holder.stage < first.stage {
			first = holder
		}
	}
	if first != nil {
		return first.refusal
	}
	return nil
}
