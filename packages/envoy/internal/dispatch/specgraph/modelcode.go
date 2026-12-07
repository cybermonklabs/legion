package specgraph

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	modelID      = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	propertyName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

// ParseModelSelector reads a model id and a property name separated by one ASCII space. The name
// is a letter or an underscore, then letters, digits, underscores and hyphens, so a check id such
// as fixture-typecheck can be one.
func ParseModelSelector(selector string) (model, property string, err error) {
	model, property, ok := strings.Cut(selector, " ")
	if !ok || !modelID.MatchString(model) || !propertyName.MatchString(property) {
		return "", "", fmt.Errorf("%w: %q", ErrSelector, Cut(selector))
	}
	return model, property, nil
}
