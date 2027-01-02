Smaller points of #22715's approval (review 6588926550), for the issue's next change after #22715 is on main. Not for #22929.
- packages/daemon worker_wait_stop_test.go: restart() has the rig's own method's name and does more; e.g. restartSettled.
- worker_wait_stop_test.go:474: this controller tick is not needed any more, whileTried applies one right after it.
- client.go:51: the field durableCatalogue holds an ETag; durableCatalogueTag says so.
