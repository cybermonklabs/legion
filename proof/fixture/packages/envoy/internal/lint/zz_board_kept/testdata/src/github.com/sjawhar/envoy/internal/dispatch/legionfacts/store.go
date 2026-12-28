package legionfacts

type Row struct{}

func (Row) At(at int) Row { return Row{} }

func read(row Row, at int) Row { return row.At(at) }
