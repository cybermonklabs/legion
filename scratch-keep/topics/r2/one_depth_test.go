package nativeclient

import "os"

func searchDepth() int {
	if os.Getenv("THREE") != "" {
		return 3
	}
	return 2
}
