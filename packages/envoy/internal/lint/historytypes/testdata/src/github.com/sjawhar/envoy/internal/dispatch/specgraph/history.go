// Package specgraph derives the state of a spec's checks from a history of commits.
package specgraph

// History is the paths whose content differs between the trees of two commits.
type History interface {
	Changed(from, to string) (paths []string, ok bool, err error)
}

// Input is what a caller of Derive gives.
type Input struct{} // allowed: an input type that is no History

// Unit is one unit of WaitCycle.
type Unit struct{}

// FixtureHistory is the history of a scenario.
type FixtureHistory struct{} // allowed: a History the list names

// Changed is the paths whose content differs.
func (FixtureHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// GitHistory is the history of a clone.
type GitHistory struct{} // allowed: a History by pointer the list names

// Changed is the paths git diff lists.
func (*GitHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// ValueHistory is a history the list names through reflect.TypeOf.
type ValueHistory struct{} // allowed: a History the list names through a value

// Changed is the paths whose content differs.
func (ValueHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// PlantedHistory is the plant: a History the list does not name.
type PlantedHistory struct{} // want `^historytypes: PlantedHistory implements History, and libraryInputTypes does not name it, so no test checks the marks of its members$`

// Changed is the paths whose content differs.
func (PlantedHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// PointerHistory implements History by pointer, and the list names only a pointer to it, which
// reflect gives no name.
type PointerHistory struct{} // want `^historytypes: PointerHistory implements History, and libraryInputTypes does not name it`

// Changed is the paths whose content differs.
func (*PointerHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// SliceHistory implements History, and the list names only a slice of it, which reflect gives no
// name.
type SliceHistory struct{} // want `^historytypes: SliceHistory implements History, and libraryInputTypes does not name it`

// Changed is the paths whose content differs.
func (SliceHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// DerivedHistory implements History through the history it embeds.
type DerivedHistory struct { // want `^historytypes: DerivedHistory implements History, and libraryInputTypes does not name it`
	FixtureHistory
}

// fixtureTrees is the judge's view of a FixtureHistory, which no caller gives.
type fixtureTrees struct{} // allowed: an unexported History is no input of a caller

// Changed is the paths whose content differs.
func (fixtureTrees) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// NarrowHistory is an interface that holds History.
type NarrowHistory interface { // allowed: an interface is no input type
	History
	Narrow() bool
}

// TestedHistory is a type whose Changed only a test file declares.
type TestedHistory struct{} // allowed: a method a test file declares is not read
