//go:build testhooks

package api

import "reflect"

func UndeclaredMembersForTest(body any, sent []byte) []string {
	return withoutRepeats(inAnyCase.undeclaredIn("", reflect.TypeOf(body), sent))
}
