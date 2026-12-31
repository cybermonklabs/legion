package goingplan

// UndoWriter is the actor recorded on the issue event that changed the field.
// It carries no credentials or acting marks.
type UndoWriter struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// UndoField is what an Undo did with one field of a change: whether it took the field back, who
// wrote the field since where it did not, and why. Beside marks a field that names what the change
// did beside its own fields and that the Undo leaves; whether the change was taken back is read
// from its own fields alone.
type UndoField struct {
	Field   string      `json:"field"`
	OK      bool        `json:"ok"`
	Beside  bool        `json:"beside,omitempty"`
	By      *UndoWriter `json:"by,omitempty"`
	Message string      `json:"message"`
}

// Own is the fields of a change itself, without the fields that name what stays beside it.
func Own(fields []UndoField) []UndoField {
	own := make([]UndoField, 0, len(fields))
	for _, field := range fields {
		if !field.Beside {
			own = append(own, field)
		}
	}
	return own
}

type UndoLine struct {
	Plan   int         `json:"plan"`
	Row    int         `json:"row"`
	Fields []UndoField `json:"fields"`
}

type Undo struct {
	Run   string     `json:"run"`
	Lines []UndoLine `json:"lines"`
}
