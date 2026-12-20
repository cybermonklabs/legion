package statements

func tested() {
	exec("select 6") // want `^test func tested: select 6$`
}
