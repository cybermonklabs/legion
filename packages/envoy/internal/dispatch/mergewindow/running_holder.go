package mergewindow

import "time"

// RunningHolderLimits is each repository's running-holder limit (spec R12, "The limit"), by the
// repository's name as the window's repository list names it. A repository it does not name has
// no running holder.
type RunningHolderLimits map[string]time.Duration
