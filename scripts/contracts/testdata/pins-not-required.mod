module example.invalid/contract-pins

go 1.27.3

replace (
 github.com/oapi-codegen/oapi-codegen/v2 v2.9.0 => example.invalid/replacement v1.0.0
)

exclude (
 github.com/swaggest/openapi-go v0.2.61
)
