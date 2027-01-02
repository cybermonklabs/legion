package mergebot

import "time"

var stallStartKinds = []string{BuildJobAdmitted, BuildJobWorker, BuildPodSeen, BuildPodEnd}

func stampBuildRead(p *StagingPush, at time.Time) { p.BuildReadAt = at }
