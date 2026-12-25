package contractstore

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

func SummaryUses(manifest contractsource.Manifest, changes []Change) ([]Use, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	if len(manifest.Unknown) != 0 {
		return nil, fmt.Errorf("cannot prove %s unused: %s", changes[0].Target(), strings.Join(manifest.Unknown, "; "))
	}
	var uses []Use
	for _, site := range manifest.Sites {
		source := fmt.Sprintf("%s:%d (%s)", site.Location.File, site.Location.Line, site.Location.Function)
		if len(site.Unknown) != 0 {
			return nil, fmt.Errorf("%s: cannot prove %s unused: %s", source, changes[0].Target(), strings.Join(site.Unknown, "; "))
		}
		for _, change := range changes {
			for _, dependency := range site.Dependencies {
				if dependency.Table == change.Table && (change.Column == "" || dependency.AllColumns || slices.Contains(dependency.Columns, change.Column)) {
					uses = append(uses, Use{Source: source, Change: change})
					break
				}
			}
		}
	}
	sortUses(uses)
	return uses, nil
}
