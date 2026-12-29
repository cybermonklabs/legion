package main

import (
	"context"
	"time"
)

type campaignFlagsReading struct {
	Job string `json:"job"`
	productionFlags
}

func (podCampaignTools) ProductionFlags(context.Context, string, string, time.Time) (productionFlags, error) {
	return productionFlags{}, nil
}
