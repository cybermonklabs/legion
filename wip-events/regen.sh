echo "EV head $(git rev-parse HEAD)"
cd packages/envoy
for tags in testhooks ""; do
  go vet -tags "$tags" ./dispatchops/... ./internal/dispatch/api/... ./internal/dispatch/app/... ./internal/dispatch/model/... ./cmd/dispatch/... > /tmp/out 2>&1; e=$?
  echo "EV vet [$tags] exit=$e"
  grep -aE '^#|\.go:[0-9]+:[0-9]+: |^vet: ' /tmp/out | sort -u | cut -c1-260 | sed 's/^/EV | /' | sed -n 1,70p
done
go run -tags testhooks ./cmd/dispatch openapi > /tmp/oa 2>&1; echo "EV openapi exit=$?"
sed -n 1,40p /tmp/oa | cut -c1-900 | sed 's/^/EV o /'
cd "$(git rev-parse --show-toplevel)"
git add -A -N . ; git diff --name-status | sed 's/^/EV f /' | sed -n 1,60p
git diff --binary | gzip -9 | base64 -w 1000 | sed 's/^/PATCH /'
echo "EV done"
