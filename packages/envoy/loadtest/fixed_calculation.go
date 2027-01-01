package main

import (
	"context"
	"errors"
	"io"

	"github.com/jackc/pgx/v5"
)

const fixedCalculationFile = "fixed-calculation.json"

const fixedCalculationSQL = `select sum(hashint8(i)) from generate_series(1, 20000000) i`

func fixedCalculationCommand([]string, io.Writer) error { return errors.New("not built") }

func fixedCalculationSession(ctx context.Context, dsn string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, dsn)
}

func timeFixedCalculation(int, int64, func() (int64, error)) (serverSpeed, error) {
	return serverSpeed{}, errors.New("not built")
}
