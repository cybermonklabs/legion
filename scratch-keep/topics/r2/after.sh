# after.sh: my tree against the commit 50170741a155, as after-5017.patch.
O=/legion/scratch/tmp/core62/topics/r2; cd /legion/scratch/tmp/infra9024-r12.Vz7asB/topics || exit 1
git diff 50170741a155 -- packages/envoy > $O/after-5017.patch; grep '^+++' $O/after-5017.patch; git diff --shortstat 50170741a155 -- packages/envoy; sha256sum $O/after-5017.patch | cut -c1-16
