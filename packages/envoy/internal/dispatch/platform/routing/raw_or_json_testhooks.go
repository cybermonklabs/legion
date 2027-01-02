//go:build testhooks

package routing

import "reflect"

// RawOrJSON is an answer that is JSON or bytes by request: Body holds a T, which Huma writes through its
// JSON format, or a []byte, which Huma writes as it is.
type RawOrJSON[T any] struct {
	JSONOf[T]
	Status             int
	ContentType        string `header:"Content-Type" hidden:"true"`
	ETag               string `header:"ETag"`
	CacheControl       string `header:"Cache-Control" hidden:"true"`
	ContentDisposition string `header:"Content-Disposition" hidden:"true"`
	Body               any
}

// JSONOf names the type of an answer's JSON where the output's Body does not. An output embeds it.
type JSONOf[T any] struct{}

func (JSONOf[T]) jsonType() reflect.Type { return reflect.TypeFor[T]() }
