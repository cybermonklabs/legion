package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

const imagesFileName = "images.json"

var imagesFileRoles = []string{"listener", "dispatch-listener", "nats"}

const dispatchRoleLabel = "dispatch-loadtest/role"

func serverBuildOf(step string, meta metaFile) (commit, digest, unread string) {
	ran, err := dispatchImagesRan(step)
	if err != nil {
		return "", "", err.Error()
	}
	switch {
	case len(ran) == 0 && meta.DispatchCommit != "":
		return meta.DispatchCommit, meta.DispatchBinarySHA256, ""
	case len(ran) == 0:
		return "", "", fmt.Sprintf("the step's pod listings (%s, %s, %s) name no image a Dispatch pod ran and meta.json names no Dispatch build, so the image the run served from is unknown",
			podsWindowStartFile, podsWindowEndFile, podsWindowDeletedFile)
	case len(ran) > 1:
		var each []string
		for _, d := range sortedKeys(ran) {
			each = append(each, fmt.Sprintf("%s (%s)", d, strings.Join(ran[d], ", ")))
		}
		return "", "", fmt.Sprintf("the Dispatch pods ran %d images: %s", len(ran), strings.Join(each, "; "))
	}
	digest = sortedKeys(ran)[0]
	images, found, err := readStepFile[map[string]string](filepath.Join(step, imagesFileName), "images", "a map of build commit or role to image reference", true)
	switch {
	case err != nil:
		return "", digest, err.Error()
	case !found:
		return "", digest, fmt.Sprintf("the step holds no %s to name the build of %s, the image the Dispatch pods ran", imagesFileName, digest)
	}
	var commits []string
	for c, ref := range images {
		if imageDigestOf(ref) == digest && !slices.Contains(imagesFileRoles, c) {
			commits = append(commits, c)
		}
	}
	slices.Sort(commits)
	switch len(commits) {
	case 1:
		return commits[0], digest, ""
	case 0:
		return "", digest, fmt.Sprintf("%s names no build of %s, the image the Dispatch pods ran", imagesFileName, digest)
	default:
		return "", digest, fmt.Sprintf("%s names %d builds of %s, the image the Dispatch pods ran: %s", imagesFileName, len(commits), digest, strings.Join(commits, ", "))
	}
}

func dispatchImagesRan(step string) (map[string][]string, error) {
	var pods []kubePod
	for _, f := range []struct{ name, noun string }{{podsWindowStartFile, "pods at the window's start"}, {podsWindowEndFile, "pods at the window's end"}} {
		l, _, err := readStepFile[kubePodList](filepath.Join(step, f.name), f.noun, "a pod listing", true)
		if err != nil {
			return nil, err
		}
		pods = append(pods, l.Items...)
	}
	deleted, _, err := readStepFile[podDeletionRecord](filepath.Join(step, podsWindowDeletedFile), "deleted pods", "a deleted-pod watch record", true)
	if err != nil {
		return nil, err
	}
	for _, e := range deleted.Events {
		pods = append(pods, e.Object)
	}
	ran := map[string][]string{}
	for _, p := range pods {
		if p.Metadata.Labels[dispatchRoleLabel] != "dispatch" {
			continue
		}
		for _, c := range p.Status.ContainerStatuses {
			if c.Name != cgroupDispatchContainer || c.ImageID == "" {
				continue
			}
			d := imageDigestOf(c.ImageID)
			if !slices.Contains(ran[d], p.Metadata.Name) {
				ran[d] = append(ran[d], p.Metadata.Name)
			}
		}
	}
	for _, names := range ran {
		slices.Sort(names)
	}
	return ran, nil
}

func imageDigestOf(ref string) string {
	if i := strings.LastIndexByte(ref, '@'); i >= 0 {
		return ref[i+1:]
	}
	return ref
}
