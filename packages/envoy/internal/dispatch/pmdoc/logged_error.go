package pmdoc

import "errors"

var refusalClasses = [...]error{
	ErrTablePadding,
	ErrBlockHTML,
	ErrMarkNotAllowed,
	ErrUnknownElement,
	ErrBlockPointer,
	ErrMisreadRendering,
	ErrRenderingRefused,
}

type Refusal struct {
	class string
	names func(error) bool
}

func SentinelRefusal(sentinel error) Refusal {
	return Refusal{class: sentinel.Error(), names: func(err error) bool { return errors.Is(err, sentinel) }}
}

func TypeRefusal[E error](class string) Refusal {
	return Refusal{class: class, names: func(err error) bool {
		_, held := errors.AsType[E](err)
		return held
	}}
}

func RefusalClass(err error, refusals ...Refusal) string {
	for _, class := range refusalClasses {
		if errors.Is(err, class) {
			return class.Error()
		}
	}
	for _, refusal := range refusals {
		if refusal.names != nil && refusal.names(err) {
			return refusal.class
		}
	}
	if errors.Is(err, ErrSchema) {
		return ErrSchema.Error()
	}
	return ""
}
