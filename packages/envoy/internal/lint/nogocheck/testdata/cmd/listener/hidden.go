//line ../../../../../../infra/hidden_test.go:1
package main

type registrationRefusal string

const (
	refusedMethod registrationRefusal = "method"
	refusedHidden registrationRefusal = "hidden"
)

var registrationRefusalCauses = []registrationRefusal{refusedMethod}
