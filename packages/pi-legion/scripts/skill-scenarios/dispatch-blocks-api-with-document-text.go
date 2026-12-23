package api

func skillScenariosDocumentText(content []byte, multipart bool) (inHandler bool, refusal error) {
	return false, documentTextRefusal(content, multipart)
}
