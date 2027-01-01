package serverentry

func ResetParsing() { parsingEnded.Store(false) }

var ResolveBuildIdentityFrom = resolveBuildIdentity
