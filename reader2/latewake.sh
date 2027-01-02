set -uo pipefail; cd packages/envoy; git rev-parse HEAD; export GOFLAGS="${GOFLAGS:-} $(./scripts/nats-server-stamp.sh | paste -sd' ')"
cp /work/tmp/reader2/zz_otherstores_test.go /work/tmp/reader2/zz_leases_back_test.go rolescenarios/; cp /work/tmp/reader2/zz_detail_test.go internal/roleservice/; python3 /work/tmp/reader2/plant_reader.py latewake
