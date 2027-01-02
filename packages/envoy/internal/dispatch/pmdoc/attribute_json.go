package pmdoc

import (
	"maps"
	"math"
	"reflect"
	"slices"
)

func nonfiniteAttrNumber(n float64) bool { return math.IsNaN(n) || math.IsInf(n, 0) }

func jsonSafeAttrs(attrs map[string]any) map[string]any {
	for key, value := range attrs {
		if replacement, changed := jsonAttrValue(value); changed {
			attrs[key] = replacement
		}
	}
	return attrs
}

func jsonAttrValue(value any) (replacement any, changed bool) {
	switch v := value.(type) {
	case float64:
		return nil, nonfiniteAttrNumber(v)
	case float32:
		return nil, nonfiniteAttrNumber(float64(v))
	case []float64:
		for _, n := range v {
			if nonfiniteAttrNumber(n) {
				out := make([]any, len(v))
				for i, n := range v {
					if !nonfiniteAttrNumber(n) {
						out[i] = n
					}
				}
				return out, true
			}
		}
	case []any:
		var out []any
		for i, item := range v {
			if replacement, changed := jsonAttrValue(item); changed {
				if out == nil {
					out = slices.Clone(v)
				}
				out[i] = replacement
			}
		}
		if out != nil {
			return out, true
		}
	case map[string]any:
		if out := jsonAttrObject(v); out != nil {
			return out, true
		}
	case BlockValues:
		if out := jsonAttrObject(v); out != nil {
			return out, true
		}
	default:
		if attrs, named, ok := namedAttrMap(value); ok {
			if out := jsonAttrObject(attrs); out != nil {
				return attrMapAs(out, named), true
			}
		}
	}
	return nil, false
}

func jsonAttrObject[M ~map[string]any](attrs M) M {
	var out M
	for key, value := range attrs {
		if replacement, changed := jsonAttrValue(value); changed {
			if out == nil {
				out = maps.Clone(attrs)
			}
			out[key] = replacement
		}
	}
	return out
}

var (
	plainAttrMap  = reflect.TypeFor[map[string]any]()
	blockValueMap = reflect.TypeFor[BlockValues]()
)

// namedAttrMap reads a map of attributes whose type has a name of its own, as each map that Yjs
// hands over has, and gives that type. BlockValues is none of these: what reads a value decides by
// itself what it does with one.
func namedAttrMap(value any) (attrs map[string]any, named reflect.Type, ok bool) {
	named = reflect.TypeOf(value)
	if named == nil || named.Kind() != reflect.Map || named == blockValueMap || !named.ConvertibleTo(plainAttrMap) {
		return nil, nil, false
	}
	return reflect.ValueOf(value).Convert(plainAttrMap).Interface().(map[string]any), named, true
}

func attrMapAs(attrs map[string]any, named reflect.Type) any {
	return reflect.ValueOf(attrs).Convert(named).Interface()
}
