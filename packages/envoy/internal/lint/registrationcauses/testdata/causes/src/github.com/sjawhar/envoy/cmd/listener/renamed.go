//line renamed_test.go:1
package main

const refusedRenamed registrationRefusal = "renamed" // want `refusedRenamed is a refusal cause that registrationRefusalCauses does not name`

var renamed registrationRefusal = "renamed_inline" // want `"renamed_inline", a refusal cause written as "renamed_inline", is the value of no constant registrationRefusalCauses names`
