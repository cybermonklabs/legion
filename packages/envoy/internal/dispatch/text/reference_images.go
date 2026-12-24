package text

import "slices"

type pickerReferenceImage struct {
	opener, closer int // the opening ! and the ] ending the alt text
}

// suppressReferenceImageMentions suppresses only the picker links inside images the body
// renderer actually drew. A missing or refused reference definition cannot hide a mention.
func suppressReferenceImageMentions(refs []Located, images []pickerReferenceImage, drawn map[int]struct{}) {
	// The bracket scan records closing order. Reading backward visits an outer image before its
	// nested images, so each reference is visited at most once even with overlapping labels.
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
