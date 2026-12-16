from --platform=linux/amd64 scratch as Build
run --network=none true
copy --from=build /a /b
