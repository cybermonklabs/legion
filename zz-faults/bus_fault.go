package bus

import "os"

func fault(name string) bool { return os.Getenv("FAULT") == name }
