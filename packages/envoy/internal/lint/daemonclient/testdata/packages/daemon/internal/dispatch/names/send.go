package names

func Send() error {
	do := http.Do
	_, err := do(nil)
	return err
}
