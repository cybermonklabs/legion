package shellword

import "fmt"

func plantedPrintf() {
	fmt.Printf("%d", "x") //nolint
}
