package routing

import "reflect"

func statesClosed(body reflect.Type) bool {
	field, stated := body.FieldByName("_")
	return stated && field.Tag.Get("additionalProperties") == "false"
}
