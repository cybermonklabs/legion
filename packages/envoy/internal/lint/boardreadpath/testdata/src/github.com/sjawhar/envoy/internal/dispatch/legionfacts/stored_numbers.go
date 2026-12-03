package legionfacts

import "time"

// storedHours decodes a read row's hours, and adds to them the time since the row was read.
func storedHours(row Row, read time.Time) float64 {
	_ = row.Facts.WorkHours                               // allowed: a stored fact that meets no length
	return row.Facts.WorkHours + time.Since(read).Hours() // want `^boardreadpath: the board's read path adds elapsed time to a stored value outside the close \(time\.Since\( on a line that names WorkHours\): only the close of each open part at the read's own clock \(internal/dispatch/legionfacts/close\.go, internal/dispatch/legion/metrics/grow\.go\) makes a length of time of a stored fact$`
}
