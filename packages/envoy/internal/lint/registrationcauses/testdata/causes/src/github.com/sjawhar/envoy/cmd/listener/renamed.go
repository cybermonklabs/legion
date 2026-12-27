//line renamed_test.go:1
package main

const refusedRenamed registrationRefusal = "renamed"

var renamed registrationRefusal = "renamed_inline"

//line renamed.go:4
// want `refusedRenamed is a refusal cause that registrationRefusalCauses does not name`

//line renamed.go:6
// want `"renamed_inline", a refusal cause written as "renamed_inline", is the value of no constant registrationRefusalCauses names`
