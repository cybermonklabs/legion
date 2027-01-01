package serverentry

func ResetParsing() {
	parsingEnded.Store(false)
	resetMarker()
}

var ResolveBuildIdentityFrom = resolveBuildIdentity
