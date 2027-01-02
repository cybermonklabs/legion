set -u
cd packages/envoy
F=internal/testnats/ownmail/mailservices/mailservices.go
GOWORK=off go test -tags natslive -c -o /tmp/with.test ./cmd/envoy-follow || exit 1
echo H4sIAAAAAAAAA51W23LjNgx9tr6C1TRbaVeRt9O3dPOwcZvubG7bOE0f2k6GkSBbMU1qSMqOJ5N/L0BS8iWXSesHmxYBEDg8ONBwyL7xYsYnwOa8Fgb0oi7AMGO5toZVXO6r1jIuS2anwDTwkgUjVinNOBP1ApgFYzMGvJgybliNnmopmVCTWjJVoRU6Cob2xipV7tcyGg4Zb+20C5ZHzTNpRFE9b5S2LIkGcTW3Mf5g0KHBL1rTsbXEJa4ntZ22t3mh5kPJrdmvlfvNJ2p329zx5ZTrIciFWg0LoYpZ/JpFLS1oycWw4LaYts3bjBE6RG4YSnmbD5ZFJb3NmCypwv9mPcSLIYjf7rXk9esZidpYkKCXtQbCHAnxqr1VjcJKV3GURsSDMVi6RcO4BseyORhDVCDsQJsM+VMoKaGwtZJowS2yZMVKxQD3V3aK3sztwDzruVrVAtgSk3D/rJqB4yKRlE4NF/MDHlsUqpU2j+yqgXU2xuq2sOwhGox9Hmzn89c/aIKm0eBzOUeiP/m8dwQcYerR4JjLi9ZeURYZu8Q2cksWIjx6IKjpsLQZNiDljM2icUkFhX68VeuWMeuSMfta+DLxwhjI0mTP96y3xMAN5UC41YaOLrgQUObsonI+jVZ3CDdGaXS94BYYF0oCGncP8qhqZeFTTiwLnZhfHWXM9Biu3X2dKUs2j6YISZoSxDb/AqIBnaTR4A79QGt2cMhM7qDNv4IdWyxknnQ8zs/4/Z/IzMSm6FJXzuO7QyaxPIyHAY+55SLBx7j/GA0C7/MRhrEwdtAmKFrhiD5VtCZhu8kccODS0FxOiEKetxiZWvvSbZvE5U8Z3PRp31HQEi/etHOsyQfKfQUZexf+d/u0qOpJxjq6WLi360L7B2ma/rxbZldnlcTEm/7CMe89Q3TfMwdsbxF31ewemv/San4roN/vkvS4EXCEnSjPEDsqrQdh5MXwwm8laQgYvYqEV4ecPG7VfQ9IiP+/EHgZAKweA7uBEjDoyBANFly02EFEsTCArt2Th1M1+ePyFEEz+biTH9eqxygn9HSrkX9va7Aj1dSAHj8iUl71N+OewzLxp2U0EB3n4jBX4zRjbv7kSCbEMOu9MOYKWyR4EsU7/l62citExvyZtNGvv2DzC+qmwGYjqPl7Jodr8DweCycmhOUMVv3Nbdl8E7yAE1glLlDq+f4CFZM1dQbd/Mh/XYC0LYrMipLHUZ6Psd+kxWvzWq1Rtxo6ha7Np7tXYnH+wCxoBQqgCqdtcew3sKfc2DMzSeKT65v4w1b2R20xA8Ls+5Pr/Nm9DzE+x+op74EG22rpoh+68qiYwJteRdS8wXF1iqNvU0XQKniTOriN7RtOg9RfOlH2ov5EpPuh5TxZkQWl7waCm4DdsCgh21B1Umiv5fS2tTURgmL7xF4U7CKkO6LvoNcvCTUl7XoovBg5rnfr0E/nn6/GrzdUPwwzFsTkaGVdP7FPn9hPHx83+mYXKtdAa9B3e+SJuZc543vFLzdaBa/GQeSP24JoOVX9DHtPr585CsUERQYhwX8Ewrvw9pYftVUF+uGRwBoJ4LJtkkDfMCmoU7D6MjxBO4yGrYCSLShsefC33DOxO9ZV30nxulSXA+HdLb6OL867WvBRRsR1Nf0LulWnpeMLAAA= | base64 -d | gunzip > $F
GOWORK=off go test -tags natslive -c -o /tmp/without.test ./cmd/envoy-follow || exit 1
cd cmd/envoy-follow
for load in 0 32; do
  for i in $(seq $load); do yes > /dev/null & done
  for which in without with; do
    for round in 1 2 3; do
      pids=
      for p in 1 2 3 4; do /tmp/$which.test -test.run '^TestFollow' -test.v -test.parallel 8 -test.timeout 180s > /tmp/$which.$load.$round.$p.log 2>&1 & pids="$pids $!"; done
      wait $pids
    done
    for t in TestFollow TestFollow_AStopLongerThanEnvoyKeepsMailIsAGap TestFollow_AnOlderCopyStandsBackWhileANewerOneRuns; do
      echo "RESULT load $load, $which the wait, $t: $(cat /tmp/$which.$load.*.log | grep -a "^--- .*: $t (" | sed 's/^--- //;s/: .*(/ /;s/)//' | sort | tr '\n' ',')"
    done
  done
  pkill yes
done
true
