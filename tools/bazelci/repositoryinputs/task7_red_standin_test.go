package repositoryinputs

import "errors"

func Check(string) (int, int, error) { return 0, 0, errors.New("repository input map is empty") }
func goRepositoryName(string) string { return "" }
func GlobalFile(string) bool { return false }
