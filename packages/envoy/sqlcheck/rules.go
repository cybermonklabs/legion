package sqlcheck

// sqlbaseline reads these string constants from the base revision. Keep every
// rule here even when its baseline is empty.
const (
	placeRule   = "place"
	dynamicRule = "dynamic"
	ownerRule   = "owner"
)

// IsRule reports whether name is a rule in this revision.
func IsRule(name string) bool {
	switch name {
	case placeRule, dynamicRule, ownerRule:
		return true
	}
	return false
}
