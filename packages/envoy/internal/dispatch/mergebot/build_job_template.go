package mergebot

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
)

type buildJobTemplate struct {
	Metadata buildJobMetadata `json:"metadata"`
	Spec     buildJobSpec     `json:"spec"`
	Rest     jsontext.Value   `json:",embed"`
}

type buildJobMetadata struct {
	Name            jsontext.Value    `json:"name,omitzero"`
	UID             jsontext.Value    `json:"uid,omitzero"`
	ResourceVersion jsontext.Value    `json:"resourceVersion,omitzero"`
	GenerateName    string            `json:"generateName"`
	Namespace       string            `json:"namespace"`
	Labels          map[string]string `json:"labels"`
	Rest            jsontext.Value    `json:",embed"`
}

type buildJobSpec struct {
	ActiveDeadlineSeconds int64            `json:"activeDeadlineSeconds"`
	Template              buildPodTemplate `json:"template"`
	Rest                  jsontext.Value   `json:",embed"`
}

type buildPodTemplate struct {
	Metadata buildPodMetadata `json:"metadata"`
	Spec     buildPodSpec     `json:"spec"`
	Rest     jsontext.Value   `json:",embed"`
}

type buildPodMetadata struct {
	Labels map[string]string `json:"labels"`
	Rest   jsontext.Value    `json:",embed"`
}

type buildPodSpec struct {
	ActiveDeadlineSeconds *int64           `json:"activeDeadlineSeconds"`
	Containers            []buildContainer `json:"containers"`
	Rest                  jsontext.Value   `json:",embed"`
}

type buildContainer struct {
	Name string         `json:"name"`
	Args []string       `json:"args,omitzero"`
	Env  []buildEnvVar  `json:"env,omitzero"`
	Rest jsontext.Value `json:",embed"`
}

type buildEnvVar struct {
	Name      string         `json:"name"`
	Value     *string        `json:"value,omitzero"`
	ValueFrom jsontext.Value `json:"valueFrom,omitzero"`
	Rest      jsontext.Value `json:",embed"`
}

func decodeJobTemplate(raw []byte) (*buildJobTemplate, *buildContainer, error) {
	job := &buildJobTemplate{}
	if err := jsonv2.Unmarshal(raw, job); err != nil {
		return nil, nil, fmt.Errorf("build-service tester: the Job template %s", faultWithoutValue(err))
	}
	containers := job.Spec.Template.Spec.Containers
	for i := range containers {
		if containers[i].Name == buildTestContainer {
			return job, &containers[i], nil
		}
	}
	return nil, nil, fmt.Errorf("build-service tester: the Job template has no container %q", buildTestContainer)
}

func faultWithoutValue(err error) string {
	var semantic *jsonv2.SemanticError
	var syntactic *jsontext.SyntacticError
	switch {
	case errors.As(err, &semantic) && semantic.JSONPointer == "":
		return "is not a JSON object"
	case errors.As(err, &semantic):
		return fmt.Sprintf("has a value of a wrong type or form at %q", semantic.JSONPointer)
	case errors.As(err, &syntactic) && errors.Is(err, jsontext.ErrDuplicateName):
		return fmt.Sprintf("gives the member %q twice", syntactic.JSONPointer)
	case errors.As(err, &syntactic):
		return fmt.Sprintf("is not valid JSON at byte %d", syntactic.ByteOffset)
	}
	return "does not decode"
}

func withLabel(labels map[string]string, key, value string) map[string]string {
	if labels == nil {
		labels = map[string]string{}
	}
	labels[key] = value
	return labels
}

func replaceStrings(raw []byte, r *strings.Replacer) ([]byte, error) {
	var out bytes.Buffer
	from, to := jsontext.NewDecoder(bytes.NewReader(raw)), jsontext.NewEncoder(&out)
	for {
		token, err := from.ReadToken()
		if errors.Is(err, io.EOF) {
			return out.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
		if token.Kind() == jsontext.KindString {
			token = jsontext.String(r.Replace(token.String()))
		}
		if err := to.WriteToken(token); err != nil {
			return nil, err
		}
	}
}
