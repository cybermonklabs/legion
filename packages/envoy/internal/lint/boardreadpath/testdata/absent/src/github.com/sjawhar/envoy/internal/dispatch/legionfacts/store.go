package legionfacts // want `^boardreadpath: internal/dispatch/legionfacts/store\.go closes no row it reads at the read's clock \(Row\.At\), so the board would serve the rows as stored$`

// ReadOpen reads the open rows as stored.
func ReadOpen(rows map[string]Row) map[string]Row {
	return rows
}
