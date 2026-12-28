package wrongvalue

func WriteFunctions() []string { return []string{"Write"} }

func StoreWriteCallSites() map[string]int {
	return map[string]int{} // want `^storewriters: StoreWriteCallSites must return a map\[string\]string literal so the rule can read the drivers it names$`
}
