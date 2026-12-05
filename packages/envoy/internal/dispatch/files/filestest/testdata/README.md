# Cloud Storage's answers to a delete

The GCS fake (`../gcs.go`) answers a `DELETE` of an object from these files, and `TestFileDeleteGCS` in `../../delete_test.go` compares the fake's 404 with `gcs-delete-404.http`.
Each file is one answer of the JSON API's object delete (`DELETE /storage/v1/b/<bucket>/o/<object>`): the status line and the headers as `curl -D` wrote them, a blank line, then the body.

`gcs-delete-204.http` is the answer for an object that existed: 204, `content-type: application/json`, and no body.

`gcs-delete-404.http` is the answer for the same object deleted again: 404, `content-type: application/json; charset=UTF-8`, and the JSON error resource whose message names the bucket and the object (`No such object: <bucket>/<object>`).
The fake writes the bucket and the object it was asked for in place of the captured ones, as Cloud Storage does.

An issue pod captured both on 2026-12-01 at 17:39:24Z from a real Cloud Storage bucket it may write, with its own credential.
It wrote one object of 5 bytes under a prefix of its own, deleted it once (the 204), and deleted it again (the 404), so the bucket holds nothing of the capture.
The bucket's name is replaced by `example-bucket`, and the 404's `content-length` is the length of the body with that shorter name.
The `date` and `x-guploader-uploadid` headers are left out.

The commands, with `<bucket>` the bucket:

```sh
obj="in/infra-4892/delete-probe-$(date -u +%Y%m%d%H%M%S)"
printf 'probe' | gcloud storage cp - "gs://<bucket>/$obj"
enc=$(jq -rn --arg s "$obj" '$s|@uri')
for n in 1 2; do
  gcloud auth print-access-token | sed 's/^/Authorization: Bearer /' |
    curl -sS -X DELETE -H @- -D "headers$n.txt" -o "body$n.txt" -w '%{http_code}\n' \
      "https://storage.googleapis.com/storage/v1/b/<bucket>/o/$enc"
done
```

`gcs-delete-<status>.http` is `headers<n>.txt` followed by `body<n>.txt`, after the replacements above.
`curl -D` ends each header line in CRLF, and the committed captures use LF line ends: the CR of each line of `headers<n>.txt` is taken out (`tr -d '\r' < "headers$n.txt"`), and the body is kept as Cloud Storage sent it.
The fake reads a capture whose header lines end in CRLF too (`readCapture`), so a capture made again without that step still loads.
