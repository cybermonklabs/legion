package podview

//lockwaits:exempt ["shared_metrics.go", "publishMetricSnapshot", "order by cache.session_id for update of cache ) update podview_metric_cache", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["shared_metrics.go", "refreshMetric", "order by cache.session_id for update of cache ) update podview_metric_cache", "a lock inside a larger statement, ahead of the write or the read it guards"]
