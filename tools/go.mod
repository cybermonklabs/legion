module github.com/sjawhar/legion/tools

go 1.27.3

require (
	github.com/jackc/pgx/v5 v5.13.0
	github.com/sjawhar/envoy v0.0.0
	github.com/spf13/cobra v1.10.2
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	golang.org/x/text v0.44.0 // indirect
)

replace github.com/sjawhar/envoy => ../packages/envoy
