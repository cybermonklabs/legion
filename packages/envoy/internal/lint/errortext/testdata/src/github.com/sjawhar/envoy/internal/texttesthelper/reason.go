package texttesthelper

import "fmt"

func Text(v any) string { return fmt.Sprintf("long formatted reason: %v", v) }
