package refs

func DocumentRetired(artifact string) string {
	return `coalesce((select true from artifact_retirements retired
		where retired.artifact_id = ` + artifact + ` limit 1), false)`
}
