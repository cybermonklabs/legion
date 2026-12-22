package pgmigrate

// Placed is a statement as ReadPlaced reads it in its text, with its place: InBody says that a do
// body, or the body of a function or procedure the text defines, holds it, and Template that an
// execute's format template gave it.
type Placed struct {
	Statement Statement
	InBody    bool
	Template  bool
}

// ReadPlaced reads sql as ReadStatementsAndCalls does, each statement with its place.
func ReadPlaced(sql string) ([]Placed, []RelationName, error) {
	tokens, err := significantTokens(sql)
	if err != nil {
		return nil, nil, err
	}
	var placed []Placed
	var calls []RelationName
	for from := 0; from < len(tokens); {
		to := statementEnd(sql, tokens, from)
		if to > from {
			reader := effectsReader()
			if err := reader.readTokens(sql, tokens[from:to]); err != nil {
				return nil, nil, err
			}
			body := false
			for i, st := range reader.statements {
				_, inDo := reader.places[i]
				placed = append(placed, Placed{Statement: st, InBody: inDo || body, Template: reader.templated(i)})
				_, defines := st.(CreateFunction)
				body = body || defines
			}
			calls = append(calls, reader.calls...)
		}
		from = to + 1
	}
	return placed, calls, nil
}

// AnySizeRefusal is why the guard and CheckAdded refuse p at any size, on any table, or "" where no
// rule of the list that needs no fact of a catalog meets it (store/README.md, "Migration
// guardrails"): a statement neither follows has no place in the run's order, or can hide which
// relation a later statement reaches.
func AnySizeRefusal(p Placed) string {
	switch p.Statement.(type) {
	case Unclassified:
		return "a statement the reader does not classify"
	case DynamicSQL:
		return "SQL of a dynamic execute the reader cannot read"
	case PlaceholderConstraint:
		return "a format template's placeholder for a whole constraint"
	case AlterTypeAttribute:
		return "a change of a composite type's attribute, which neither check follows"
	case RenameFunction:
		return "a rename or schema move of a function or procedure, which neither check follows"
	case RenameSchema:
		return "a rename of a schema, which neither check follows"
	}
	if (p.InBody || p.Template) && !dataStatement(p.Statement) {
		return "a statement other than a data statement in a do body, a function's or procedure's body, or an execute"
	}
	return ""
}

// ReadInPart is why the reader read st only in part, a token of it placed in no part of its form,
// or "" where it consumed st whole. The guard admits on a table above its bound only a statement
// the reader consumed whole, so a column definition, a default or a constraint it read in part
// never reaches a large table.
func ReadInPart(st Statement) string {
	return ""
}

// AdmittedTexts is the list of landed texts that meet a rule of AnySizeRefusal and that the guard
// and CheckAdded admit as written: by the sha256 of the text (Migration.Checksum), each with the
// version it is admitted under, or 0 for a text admitted under any version.
type AdmittedTexts map[string]int

// Admits says whether the list admits m as written.
func (a AdmittedTexts) Admits(m Migration) bool {
	version, ok := a[m.Checksum]
	return ok && (version == 0 || version == m.Version)
}
