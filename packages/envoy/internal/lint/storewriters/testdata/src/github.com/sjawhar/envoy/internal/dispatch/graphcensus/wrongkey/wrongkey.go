package wrongkey

func WriteFunctions() []string { return []string{"Write"} }

func StoreWriteCallSites() map[int]string {
	return map[int]string{} // want `^storewriters: StoreWriteCallSites must return a map\[string\]string literal so the rule can read the drivers it names$`
}
