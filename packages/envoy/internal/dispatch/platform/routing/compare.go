package routing

import "fmt"

// RecordedMount pairs the registered ServeMux pattern with the row and package that used it.
// Leave Row and MounterPackage zero for a pattern registered without a Path.
type RecordedMount struct {
	Pattern        string
	Row            Row
	MounterPackage string
}

// CompareMounts reports faults for one mux. Each declaration for that mux must be mounted
// once by its declaring package. recorded contains only registrations on that mux, with any
// registrations from the API route table already removed.
func CompareMounts(recorded []RecordedMount, declared []Row, mux string) []string {
	counts := make(map[Row]int)
	for _, row := range declared {
		if row.Mux == mux {
			counts[row] = 0
		}
	}

	var faults []string
	for _, mount := range recorded {
		if mount.Row.Package == "" {
			faults = append(faults, fmt.Sprintf("%s mux: %q mounted without a row", mux, mount.Pattern))
			continue
		}
		count, ok := counts[mount.Row]
		if !ok || mount.Pattern != mount.Row.muxPattern() {
			faults = append(faults, fmt.Sprintf("%s mux: %q mounted by %s through a row not declared for this pattern on this mux", mux, mount.Pattern, mount.MounterPackage))
			continue
		}
		if mount.MounterPackage != mount.Row.Package {
			faults = append(faults, fmt.Sprintf("%s mux: %q declared by %s but mounted by %s", mux, mount.Pattern, mount.Row.Package, mount.MounterPackage))
		}
		counts[mount.Row] = count + 1
		if count == 1 {
			faults = append(faults, fmt.Sprintf("%s mux: %q declared by %s and mounted more than once", mux, mount.Pattern, mount.Row.Package))
		}
	}

	for _, row := range declared {
		if row.Mux == mux && counts[row] == 0 {
			faults = append(faults, fmt.Sprintf("%s mux: %q declared by %s but not mounted", mux, row.muxPattern(), row.Package))
		}
	}
	return faults
}
