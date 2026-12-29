package api

type deploysTestOptions struct {
	deployRecorderRows   DeployRecorderRows
	deployRecorderOrigin int64
}

func deploysTestInput(options deploysTestOptions) DeploysDepsInput {
	return DeploysDepsInput{
		DeployRecorderRows:   options.deployRecorderRows,
		DeployRecorderOrigin: options.deployRecorderOrigin,
	}
}
