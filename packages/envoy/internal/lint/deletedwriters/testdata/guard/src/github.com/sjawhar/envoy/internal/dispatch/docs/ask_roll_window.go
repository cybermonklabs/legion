// Package docs declares the roll-window helper as methods of several types, each opening other
// than with its fleet guard.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

type (
	noIf      struct{ twoBuilds bool }
	notNot    struct{ twoBuilds bool }
	notIdent  struct{ fleet struct{ twoBuilds bool } }
	twoBodies struct{ twoBuilds bool }
	bare      struct{ twoBuilds bool }
	notNil    struct{ twoBuilds bool }
	empty     struct{}
	declared  struct{}
)

func log() {}

func (w noIf) rollWindowAskAttributes() func(*pmdoc.Node) bool { // want "^deletedwriters: rollWindowAskAttributes does not open with its fleet guard, `if !<ident> \\{ return nil \\}`: the roll-window helper keeps the copy in step with the asks row while two builds serve, and returns nothing on a fleet of one build$"
	log()
	if !w.twoBuilds {
		return nil
	}
	return nil
}

func (w notNot) rollWindowAskAttributes() func(*pmdoc.Node) bool { // want `^deletedwriters: rollWindowAskAttributes does not open with its fleet guard`
	if w.twoBuilds {
		return nil
	}
	return nil
}

func (w notIdent) rollWindowAskAttributes() func(*pmdoc.Node) bool { // want `^deletedwriters: rollWindowAskAttributes does not open with its fleet guard`
	if !w.fleet.twoBuilds {
		return nil
	}
	return nil
}

func (w twoBodies) rollWindowAskAttributes() func(*pmdoc.Node) bool { // want `^deletedwriters: rollWindowAskAttributes does not open with its fleet guard`
	twoBuilds := w.twoBuilds
	if !twoBuilds {
		log()
		return nil
	}
	return nil
}

func (w bare) rollWindowAskAttributes() { // want `^deletedwriters: rollWindowAskAttributes does not open with its fleet guard`
	twoBuilds := w.twoBuilds
	if !twoBuilds {
		return
	}
}

func (w notNil) rollWindowAskAttributes() bool { // want `^deletedwriters: rollWindowAskAttributes does not open with its fleet guard`
	twoBuilds := w.twoBuilds
	if !twoBuilds {
		return false
	}
	return true
}

func (empty) rollWindowAskAttributes() {} // want `^deletedwriters: rollWindowAskAttributes does not open with its fleet guard`

func (declared) rollWindowAskAttributes(twoBuilds bool) func(*pmdoc.Node) bool { // allowed: it opens with its fleet guard
	if !twoBuilds {
		return nil
	}
	return func(*pmdoc.Node) bool { return true }
}
