package namedmap

type callSites map[string]string

func WriteFunctions() []string { return []string{"Write"} }

func StoreWriteCallSites() callSites {
	return callSites{
		"namedmap/write.go#Write": "namedmap#TestWrite",
	}
}
