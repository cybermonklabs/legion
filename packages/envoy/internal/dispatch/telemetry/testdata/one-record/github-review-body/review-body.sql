SELECT kind, action, number, JSONExtractString(payload, 'review_id'), lengthUTF8(JSONExtractString(payload, 'body')),
    endsWith(JSONExtractString(payload, 'body'), 'last line'), JSONExtractString(payload, 'body_truncated')
FROM events.github_deliveries FINAL
WHERE repository = 'acme/widgets' AND kind = 'review'
