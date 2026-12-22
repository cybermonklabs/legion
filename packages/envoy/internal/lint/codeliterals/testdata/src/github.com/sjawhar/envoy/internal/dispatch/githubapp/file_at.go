package githubapp // want `^codeliterals: the allow list names "NOT_FOUND" in githubapp/file_at\.go, which holds no such literal where a code is spelled: remove the entry$`

func fileAt(kind string) bool { return kind == "MISSING" }
