package itemblocks // want package:`\Q") internal/dispatch/itemblocks (declares 1): itemblocks.Check {}}\E$`

// Check is the shared check of a body: it does nothing a rule reads, and the summary keeps it
// all the same, so a rule can tell it gone.
func Check(field, body string) error { return nil }
