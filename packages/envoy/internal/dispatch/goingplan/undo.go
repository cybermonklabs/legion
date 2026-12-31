package goingplan

// UndoWriter is the actor recorded on the issue event that changed the field.
// It carries no credentials or acting marks.
type UndoWriter struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type UndoField struct {
	Field   string      `json:"field"`
	OK      bool        `json:"ok"`
	By      *UndoWriter `json:"by,omitempty"`
	Message string      `json:"message"`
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
