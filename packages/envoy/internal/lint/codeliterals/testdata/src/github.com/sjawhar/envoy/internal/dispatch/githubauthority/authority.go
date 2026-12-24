package githubauthority

func visible(visibility string) bool {
	switch visibility {
	case "PUBLIC", "INTERNAL":
		return true
	}
	return false
}
