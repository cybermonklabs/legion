package workflowstore

import "fmt"

func GeneratedProductionTaskKey(generation int64, serves string) string {
	return fmt.Sprintf("generated/production/%d/%s", generation, serves)
}
