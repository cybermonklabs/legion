package text

import "slices"

type pickerReferenceImage struct {
	opener, closer int
}

func suppressReferenceImageMentions(refs []Located, images []pickerReferenceImage, drawn map[int]struct{}) {
	next := len(refs) - 1
	for _, image := range slices.Backward(images) {
		if _, ok := drawn[image.opener]; !ok {
			continue
		}
		for next >= 0 && refs[next].Offset >= image.closer {
			next--
		}
		for next >= 0 && refs[next].Offset > image.opener {
			refs[next].PersonMention = false
			next--
		}
	}
}
