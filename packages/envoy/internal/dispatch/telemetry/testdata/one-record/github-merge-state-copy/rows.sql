SELECT fact_key, delivery_id, kind, action, number, subject
FROM events.github_deliveries FINAL
WHERE repository = 'acme/sprockets'
ORDER BY fact_key
