// Package origins calls a row's Scan on rows of each origin: a call's result, chained or held in a
// local set once, which Call.From names, and a parameter or a local set twice, which it does not.
package origins

// Row is a row a source answers.
type Row interface {
	Scan(dest ...any) error
}

// Source answers rows.
type Source interface {
	Row(key string) Row
}

func Chained(s Source) error {
	return s.Row("a").Scan() // want `from line 16`
}

func Local(s Source) error {
	r := s.Row("b")
	return r.Scan() // want `from line 20`
}

func Declared(s Source) error {
	var r = s.Row("c")
	return r.Scan() // want `from line 25`
}

func SetTwice(s Source) error {
	r := s.Row("d")
	r = s.Row("e")
	return r.Scan()
}

func Param(r Row) error {
	return r.Scan()
}
