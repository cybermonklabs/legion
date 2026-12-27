package pmdoc

import "testing"

func benchmarkDocument(b *testing.B) (*Node, ValidDocument) {
	b.Helper()
	size := realSizeDocuments[0]
	doc := parseRealSize(b, size.bytes, size.seed)
	EnsureBlockIDs(doc)
	valid, err := ValidateDocument(doc, "benchmark")
	if err != nil {
		b.Fatalf("validate the %s document: %v", size.name, err)
	}
	return doc, valid
}

func benchmarkTableID(b *testing.B, doc *Node) string {
	b.Helper()
	var found string
	Walk(doc, func(node *Node) bool {
		if node.Type != "table" || len(node.Children) < 3 {
			return true
		}
		for _, row := range node.Children {
			if len(row.Children) < 2 {
				return true
			}
		}
		found = node.ID()
		return found == ""
	})
	if found == "" {
		b.Fatal("the generated document holds no table with a row and a column to spare")
	}
	return found
}

func benchmarkMovedBlockID(b *testing.B, doc *Node) string {
	b.Helper()
	for index := len(doc.Children) - 1; index >= 0; index-- {
		if id := doc.Children[index].ID(); id != "" {
			return id
		}
	}
	b.Fatal("the generated document holds no top-level block with an id")
	return ""
}

func BenchmarkMoveBlock(b *testing.B) {
	doc, valid := benchmarkDocument(b)
	blockID := benchmarkMovedBlockID(b, doc)
	target := Range{From: 0, To: nodeSize(doc.Children[0])}
	b.Run("Function", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := MoveBlock(doc, blockID, target, true); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Method", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := valid.MoveBlock(blockID, target, true, AgreeWithReadBack); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkFindHeading(b *testing.B) {
	doc, valid := benchmarkDocument(b)
	titles := headingTitlesIn(doc)
	if len(titles) == 0 {
		b.Fatal("the generated document holds no heading")
	}
	title := titles[len(titles)-1]
	b.Run("Function", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := FindHeading(doc, title, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Method", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := valid.FindHeading(title, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkDeleteTableRow(b *testing.B) {
	doc, valid := benchmarkDocument(b)
	tableID := benchmarkTableID(b, doc)
	b.Run("Function", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := DeleteTableRow(doc, tableID, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Method", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := valid.DeleteTableRow(tableID, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkDeleteTableColumn(b *testing.B) {
	doc, valid := benchmarkDocument(b)
	tableID := benchmarkTableID(b, doc)
	b.Run("Function", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := DeleteTableColumn(doc, tableID, 0); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Method", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := valid.DeleteTableColumn(tableID, 0); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkTableRowMarks(b *testing.B) {
	doc, valid := benchmarkDocument(b)
	tableID := benchmarkTableID(b, doc)
	b.Run("Function", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := TableRowMarks(doc, tableID, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Method", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := valid.TableRowMarks(tableID, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkTableColumnMarks(b *testing.B) {
	doc, valid := benchmarkDocument(b)
	tableID := benchmarkTableID(b, doc)
	b.Run("Function", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := TableColumnMarks(doc, tableID, 0); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Method", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := valid.TableColumnMarks(tableID, 0); err != nil {
				b.Fatal(err)
			}
		}
	})
}
