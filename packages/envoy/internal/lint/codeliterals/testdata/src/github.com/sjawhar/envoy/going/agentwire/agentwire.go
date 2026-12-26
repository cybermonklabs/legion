package agentwire

const Version = "agent/v1"
const CallHello = "hello"
const StateWaiting = "waiting"
const CodeLimit = 4096

const CodeUnauthorized = "UNAUTHORIZED" // want `agentwire.CodeUnauthorized.*outside apicode`
const CodeComputed = "CALL_" + "FAILED" // want `agentwire.CodeComputed.*outside apicode`

var CodeRuntime = protocolName() // want `agentwire.CodeRuntime.*outside apicode`

func protocolName() string { return "TOO_LARGE" }
