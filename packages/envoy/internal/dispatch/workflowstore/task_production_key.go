package workflowstore

import "fmt"

func GeneratedProductionTaskKey(generation int64, serves string) string {
	return fmt.Sprintf("generated/production/%d/%s", generation, serves)
}

func IsGeneratedProductionTask(key string) bool {
	duty, generated := generatedTaskOf(key)
	return generated && duty.role == generatedProduction
}
