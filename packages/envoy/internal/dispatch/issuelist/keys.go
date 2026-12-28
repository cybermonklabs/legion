package issuelist

const (
	SortStatus   = "status"
	SortRank     = "rank"
	SortPriority = "priority"
	SortUpdated  = "updated"
	SortCreated  = "created"
)

type Keys struct {
	Sort         string
	Descending   bool
	Group        string
	Assignee     string
	WithoutLabel []string
	Ancestor     string
	Cursor       *string
	BoardFilters
}

func (k Keys) Rank() bool { return k.Sort == SortRank }

type ConflictError struct{ A, B string }

func (e *ConflictError) Error() string {
	return e.A + " cannot be used with " + e.B
}

func (k Keys) Validate(parent string, offset int) error {
	switch {
	case k.Roots && parent != "":
		return &ConflictError{"roots", "parent"}
	case k.Roots && k.Ancestor != "":
		return &ConflictError{"roots", "ancestor"}
	case parent != "" && k.Ancestor != "":
		return &ConflictError{"parent", "ancestor"}
	case k.Cursor != nil && offset != 0:
		return &ConflictError{"cursor", "offset"}
	case k.Cursor != nil && k.Sort == "":
		return &ConflictError{"cursor", "no sort"}
	}
	return nil
}
