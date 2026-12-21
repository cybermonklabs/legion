module example.invalid/contract-pins

go 1.27.3

tool (
 github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen
 example.invalid/other/cmd/tool
)

require (
 github.com/oapi-codegen/oapi-codegen/v2 v2.9.0
 example.invalid/other v1.0.0
)
