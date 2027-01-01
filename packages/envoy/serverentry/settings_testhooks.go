//go:build testhooks

package serverentry

func checkRead(parsed bool, name string) {
	if !parsed {
		panic("serverentry: read of " + name + " before argument parsing ended")
	}
}
