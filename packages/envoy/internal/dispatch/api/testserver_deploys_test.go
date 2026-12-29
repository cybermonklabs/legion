package api

type deploysTestOptions struct {
	deployRecorderRows DeployRecorderRows
}

func deploysTestInput(options deploysTestOptions) DeploysDepsInput {
	return DeploysDepsInput{DeployRecorderRows: options.deployRecorderRows}
}
