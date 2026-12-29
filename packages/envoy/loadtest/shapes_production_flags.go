package main

type shapeProductionFlags struct {
	Reading     *productionFlags      `json:"reading"`
	NotCompared string                `json:"not_compared"`
	Differences []shapeFlagDifference `json:"differences"`
}

type shapeFlagDifference struct {
	Name       string `json:"name"`
	Production string `json:"production"`
	Instance   string `json:"instance"`
	Reason     string `json:"reason"`
}
