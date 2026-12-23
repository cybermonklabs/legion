# The raw capture block of the plan, run on nats-1 by spike.sh raw_block.
RUN=/work/capture/taps/server-1
PORT=14221
MONITOR=18221
PS4='+ $(date -u +%FT%T.%NZ) '
set -x
set -eo pipefail
observer_pids=()
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '_INBOX.capture.>' 240 > "$RUN/inbox-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '$JS.API.>' 240 > "$RUN/api-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '$JS.ACK.>' 240 > "$RUN/ack-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer 'notifications.capture.>,capture.stream' 240 > "$RUN/publish-copies.wire" &
observer_pids+=("$!")
python3 "$RUN/spike/observe.py" "$PORT" capture-observer '$JS.EVENT.ADVISORY.CONSUMER.>' 240 > "$RUN/consumer-advisories.wire" &
observer_pids+=("$!")
ready=0
for _ in $(seq 1 30); do
    curl -sS --fail -m 3 "http://127.0.0.1:$MONITOR/connz?subs=1" > "$RUN/observer-readiness.json"
    if jq -e '[.connections[]? | select(.name == "capture-observer") | .subscriptions_list[]?] as $s
      | all("_INBOX.capture.>", "$JS.API.>", "$JS.ACK.>", "notifications.capture.>", "capture.stream", "$JS.EVENT.ADVISORY.CONSUMER.>"; . as $x | any($s[]; . == $x))' "$RUN/observer-readiness.json" > /dev/null; then
        ready=1
        break
    fi
    sleep 1
done
[ "$ready" = 1 ] || { echo 'raw observers never became ready' >&2; exit 1; }
sleep 1
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' > /dev/null &
sleep 0.5
curl -sS "http://127.0.0.1:$MONITOR/connz?subs=1" > "$RUN/connz-subs.json"
wait $!
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' > "$RUN/api-success.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.INFO.CAPTURE_MISSING' > "$RUN/api-json-error.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-denied '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' > "$RUN/api-permission-denied.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.CREATE.CAPTURE_PUBLISH' '{"name":"CAPTURE_PUBLISH","subjects":["capture.stream"],"max_msgs":1,"discard":"new","storage":"memory","num_replicas":3}' > "$RUN/publish-setup.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.PURGE.CAPTURE_PUBLISH' > "$RUN/publish-purge.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted capture.stream > "$RUN/publish-success.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted capture.stream > "$RUN/publish-json-error.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.STREAM.CREATE.CAPTURE_DIRECT' '{"name":"CAPTURE_DIRECT","subjects":["capture.direct"],"allow_direct":true,"storage":"memory","num_replicas":3}' > "$RUN/direct-setup.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted capture.direct '{"error":{"code":503,"err_code":10039,"description":"stored user data"}}' > "$RUN/direct-store.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.DIRECT.GET.CAPTURE_DIRECT' '{"seq":1}' > "$RUN/api-direct-get-json-body.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.DIRECT.GET.CAPTURE_DIRECT' '{"seq":999999}' > "$RUN/api-direct-get-missing.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS' '{"offset":0}' > "$RUN/api-consumer-names.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-denied capture.stream > "$RUN/publish-permission-denied.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING' > "$RUN/next-accepted.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-denied '$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING' > "$RUN/next-denied.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted notifications.capture.one '{"capture":1}' > "$RUN/stored-one.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_pull' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"capture_pull","ack_policy":"explicit","deliver_policy":"all"}}' > "$RUN/consumer-create.wire"
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_pull +ACK > "$RUN/pull-delivery.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_term' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"capture_term","ack_policy":"explicit","deliver_policy":"all"}}' > "$RUN/consumer-create-term.wire"
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_term +TERM > "$RUN/pull-term.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_maxdeliver' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"capture_maxdeliver","ack_policy":"explicit","deliver_policy":"all","max_deliver":1,"ack_wait":1000000000}}' > "$RUN/consumer-create-maxdeliver.wire"
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_maxdeliver none > "$RUN/pull-maxdeliver-first.wire"
sleep 2
python3 "$RUN/spike/pull-ack.py" "$PORT" capture-accepted capture_maxdeliver none > "$RUN/pull-maxdeliver-second.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted notifications.capture.dup '{"capture":2}' "Nats-Msg-Id: capture-dup-$PORT" > "$RUN/publish-msgid-first.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted notifications.capture.dup '{"capture":2}' "Nats-Msg-Id: capture-dup-$PORT" > "$RUN/publish-msgid-duplicate.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_pull' > "$RUN/consumer-delete.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_term' > "$RUN/consumer-delete-term.wire"
python3 "$RUN/spike/raw-request.py" "$PORT" capture-accepted '$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_maxdeliver' > "$RUN/consumer-delete-maxdeliver.wire"
for observer in "${observer_pids[@]}"; do
    wait "$observer"
done
