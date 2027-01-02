package main

import (
	"context"
	"fmt"
)

const (
	sqlEventDeliveryView = "select to_regclass('public.event_delivery') is not null"
	eventsRelation       = "public.events"
	deliveryRelation     = "public.event_delivery"
)

func byEventDelivery(ctx context.Context, db loopQuerier, inEvents, inState string) (string, error) {
	var moved bool
	if err := db.QueryRow(ctx, sqlEventDeliveryView).Scan(&moved); err != nil {
		return "", fmt.Errorf("%s: %w", sqlEventDeliveryView, err)
	}
	if moved {
		return inState, nil
	}
	return inEvents, nil
}
