package writeguards

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func RegistryRawDrain(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = advisorystore.DrainDeliveryChanges(ctx, conn, 1)
	return err
}

func RegistryRawFill(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, _, _, err = advisorystore.FillMeaningVectorsBatch(ctx, conn, 1)
	return err
}

func RegistryRecordedDrain(ctx context.Context, db *store.Pool) error {
	_, err := advisorystore.DrainDeliveryChanges(ctx, db, 1)
	return err
}

func RegistryRecordedFill(ctx context.Context, db *store.Pool) error {
	_, _, _, err := advisorystore.FillMeaningVectorsBatch(ctx, db, 1)
	return err
}
