-- pgmigrate:non-transactional
-- replaces: 20261126203311_delivery_run_jobs_failed.up.sql sha256:784b652a43e59fa41807a1e1d5ce3a7bd208d50ff5e3b3f09934d3c13d4c02ab
-- replaces: 20261126203311_delivery_run_jobs_failed.up.sql sha256:32ebcf717a1b16011997cabe6236bfb5898211e56f6336e25a8d9d733e560efb
-- replaces: 20261126203311_delivery_run_jobs_failed.up.sql sha256:4def3aa7dc7c4169c84d36954b8590c246b1168c1f117f61953413a3bef543d3
-- replaces: 20261126203311_delivery_run_jobs_failed.up.sql sha256:2d629c2d797ab48ee956ca91b6a7473d5ea121bbedb1374c97293acfd55c321a
-- Served delivery.FailedJobs and delivery.RootFailingJob for the Delivery timeline.
create index concurrently if not exists delivery_run_jobs_failed on delivery_run_jobs (repo, run_id)
    where conclusion = 'failure';
