package requiredmembers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type shape struct {
	value      any
	objects    []objectPlace
	choices    []string
	omitted    []omittedCandidate
	pathValues map[string]string
	minimal    bool
}

type omittedCandidate struct {
	pointer string
	parent  []string
	name    string
	value   any
}

type objectPlace struct {
	path       []string
	required   []string
	properties []string
}

type walk struct {
	document schema
	active   map[string]int
	expand   bool
	everyArm bool
	// whole builds each member that the sample holds, and no other. The sample satisfies the schema.
	whole    bool
	valid    func(schema, any) error
	seedPath map[string]string
}

func (w *walk) build(raw schema, sample any, path []string) ([]shape, error) {
	expand := w.expand
	if ref := text(raw["$ref"]); ref != "" {
		if w.active[ref] > 1 {
			return nil, fmt.Errorf("%s at %s has no finite witness", ref, pointer(path))
		}
		if w.active[ref] > 0 {
			w.expand = false
			defer func() { w.expand = expand }()
		}
		w.active[ref]++
		defer func() { w.active[ref]-- }()
	}
	stated, err := resolve(w.document, raw)
	if err != nil {
		return nil, err
	}
	if arms := array(stated["allOf"]); len(arms) > 0 {
		common, err := w.flattenAllOf(stated, map[string]bool{})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pointer(path), err)
		}
		return w.build(common, sample, path)
	}
	for _, keyword := range []string{"oneOf", "anyOf"} {
		arms := array(stated[keyword])
		if len(arms) == 0 {
			continue
		}
		return w.buildUnion(stated, keyword, arms, sample, path)
	}
	switch schemaType(stated) {
	case "object":
		return w.buildObject(stated, sample, path)
	case "array":
		return w.buildArray(stated, sample, path)
	default:
		value, err := scalar(stated, sample)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pointer(path), err)
		}
		if w.valid != nil {
			if err := w.valid(stated, value); err != nil {
				value, err = scalar(stated, nil)
				if err != nil {
					return nil, err
				}
				if err := w.valid(stated, value); err != nil {
					return nil, fmt.Errorf("%s: scalar witness: %w", pointer(path), err)
				}
			}
		}
		return []shape{{value: value}}, nil
	}
}

func (w *walk) flattenAllOf(stated schema, seen map[string]bool) (schema, error) {
	common := maps.Clone(stated)
	delete(common, "allOf")
	for _, arm := range array(stated["allOf"]) {
		ref := text(object(arm)["$ref"])
		if ref != "" && seen[ref] {
			return nil, fmt.Errorf("allOf cycle at %s", ref)
		}
		next := maps.Clone(seen)
		if next == nil {
			next = map[string]bool{}
		}
		if ref != "" {
			next[ref] = true
		}
		resolved, err := resolve(w.document, arm)
		if err != nil {
			return nil, err
		}
		flat, err := w.flattenAllOf(resolved, next)
		if err != nil {
			return nil, err
		}
		common, err = intersect(common, flat)
		if err != nil {
			return nil, err
		}
	}
	return common, nil
}

func (w *walk) buildArm(ref string, stated schema, sample any, path []string) ([]shape, error) {
	if ref == "" {
		return w.build(stated, sample, path)
	}
	if w.active[ref] > 1 {
		return nil, fmt.Errorf("%s at %s has no finite witness", ref, pointer(path))
	}
	expand := w.expand
	if w.active[ref] > 0 {
		w.expand = false
	}
	w.active[ref]++
	defer func() {
		w.active[ref]--
		w.expand = expand
	}()
	return w.build(stated, sample, path)
}

func (w *walk) buildUnion(stated schema, keyword string, arms []any, sample any, path []string) ([]shape, error) {
	common := maps.Clone(stated)
	delete(common, keyword)
	pathParam, pathMapping := pathDiscriminator(stated)
	seedPathVal := ""
	if pathParam != "" {
		seedPathVal = w.seedPath[pathParam]
	}
	bodyDisc := text(object(stated["discriminator"])["propertyName"])
	if bodyDisc == "" {
		bodyDisc = text(object(stated["x-discriminator"])["propertyName"])
	}
	var forms []shape
	var failures []string
	preferred := -1
	for index, arm := range arms {
		armRef := text(object(arm)["$ref"])
		resolved, err := resolve(w.document, arm)
		if err != nil {
			return nil, err
		}
		merged, err := intersect(common, resolved)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s/%d: %v", keyword, index, err))
			continue
		}
		if w.whole && w.valid(merged, sample) != nil {
			continue
		}
		built, err := w.buildArm(armRef, merged, sample, path)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s/%d: %v", keyword, index, err))
			continue
		}
		pathChoices := pathChoicesForArm(armRef, pathMapping, seedPathVal)
		armAdded := 0
		var lastInvalid error
		for _, form := range built {
			if w.valid != nil {
				if err := w.valid(stated, form.value); err != nil {
					lastInvalid = err
					continue
				}
			}
			name := armRef
			if name == "" {
				name = strconv.Itoa(index)
			}
			if len(pathChoices) == 0 {
				candidate := form
				candidate.choices = append([]string{pointer(path) + "/" + keyword + "/" + name}, form.choices...)
				if preferred < 0 && bodyDisc != "" && matchesDiscriminator(sample, candidate.value, bodyDisc) {
					preferred = len(forms)
				}
				forms = append(forms, candidate)
				armAdded++
				continue
			}
			for _, pick := range pathChoices {
				candidate := form
				candidate.pathValues = maps.Clone(form.pathValues)
				if candidate.pathValues == nil {
					candidate.pathValues = map[string]string{}
				}
				candidate.pathValues[pathParam] = pick
				candidate.choices = append([]string{pointer(path) + "/" + keyword + "/" + pathParam + "=" + pick}, form.choices...)
				if preferred < 0 && pick == seedPathVal {
					preferred = len(forms)
				}
				forms = append(forms, candidate)
				armAdded++
			}
		}
		if armAdded == 0 {
			if lastInvalid != nil {
				failures = append(failures, fmt.Sprintf("%s/%d: witness rejected by union schema: %v", keyword, index, lastInvalid))
			} else {
				failures = append(failures, fmt.Sprintf("%s/%d: arm produced no valid witness", keyword, index))
			}
		}
	}
	if len(forms) == 0 || (w.expand && len(failures) > 0) {
		return nil, fmt.Errorf("%s: union arms have no finite witness: %s", pointer(path), strings.Join(failures, "; "))
	}
	if preferred > 0 {
		chosen := forms[preferred]
		forms = append([]shape{chosen}, append(forms[:preferred], forms[preferred+1:]...)...)
	}
	if !w.expand && !w.everyArm {
		return forms[:1], nil
	}
	return distinctShapes(forms), nil
}

func pathDiscriminator(stated schema) (string, map[string]string) {
	disc := object(stated["x-discriminator"])
	if text(disc["in"]) != "path" {
		return "", nil
	}
	name := text(disc["name"])
	rawMapping := object(disc["mapping"])
	if name == "" || len(rawMapping) == 0 {
		return "", nil
	}
	mapping := map[string]string{}
	for key, val := range rawMapping {
		if ref := text(val); ref != "" {
			mapping[key] = ref
		}
	}
	return name, mapping
}

func pathChoicesForArm(armRef string, mapping map[string]string, seedVal string) []string {
	if len(mapping) == 0 || armRef == "" {
		return nil
	}
	var picks []string
	for _, key := range slices.Sorted(maps.Keys(mapping)) {
		if mapping[key] == armRef {
			picks = append(picks, key)
		}
	}
	if seedVal != "" && slices.Contains(picks, seedVal) {
		picks = append([]string{seedVal}, slices.DeleteFunc(picks, func(s string) bool { return s == seedVal })...)
	}
	return picks
}

func matchesDiscriminator(sample, candidate any, property string) bool {
	want, ok := object(sample)[property]
	if !ok {
		return false
	}
	got, ok := object(candidate)[property]
	return ok && sameValue(want, got)
}

func (w *walk) buildObject(stated schema, sample any, path []string) ([]shape, error) {
	properties := object(stated["properties"])
	required := stringArray(stated["required"])
	slices.Sort(required)
	members := slices.Sorted(maps.Keys(properties))
	base := shape{
		value:   map[string]any{},
		objects: []objectPlace{{path: slices.Clone(path), required: required, properties: members}},
	}
	type childForms struct {
		name     string
		required bool
		forms    []shape
	}
	var children []childForms
	for _, name := range members {
		child := object(properties[name])
		if child["readOnly"] == true {
			continue
		}
		need := slices.Contains(required, name)
		structural := w.structural(child, map[string]bool{})
		childPath := append(slices.Clone(path), name)
		if _, held := object(sample)[name]; held && w.whole && !w.recursive(child) {
			need = true
		}
		if !need {
			if w.whole || !w.expand && w.recursive(child) {
				continue
			}
			candidate, err := w.omittedValue(child, object(sample)[name], childPath)
			if err != nil {
				return nil, err
			}
			base.omitted = append(base.omitted, omittedCandidate{
				pointer: "/body" + pointer(childPath),
				parent:  slices.Clone(path),
				name:    name,
				value:   candidate,
			})
			if !w.expand || !structural {
				continue
			}
		}
		built, err := w.build(child, object(sample)[name], childPath)
		if err != nil {
			return nil, err
		}
		children = append(children, childForms{name, need, built})
		if need {
			base = withMember(base, name, built[0])
		}
	}
	for _, name := range required {
		if _, held := properties[name]; !held {
			return nil, fmt.Errorf("%s: required member %s has no schema", pointer(path), name)
		}
	}
	minimum := integer(stated["minProperties"])
	if minimum > len(base.value.(map[string]any)) && !w.whole {
		for _, name := range members {
			if len(base.value.(map[string]any)) >= minimum {
				break
			}
			if _, held := base.value.(map[string]any)[name]; held || object(properties[name])["readOnly"] == true {
				continue
			}
			built, err := w.build(object(properties[name]), object(sample)[name], append(slices.Clone(path), name))
			if err != nil {
				return nil, err
			}
			base = withMember(base, name, built[0])
			base.omitted = slices.DeleteFunc(base.omitted, func(o omittedCandidate) bool {
				return slices.Equal(o.parent, path) && o.name == name
			})
		}
		if len(base.value.(map[string]any)) < minimum {
			return nil, fmt.Errorf("%s: minProperties %d cannot be inhabited", pointer(path), minimum)
		}
	}
	forms := []shape{base}
	if !w.expand && !w.everyArm {
		return forms, nil
	}
	for _, child := range children {
		for index, variant := range child.forms {
			if child.required && index == 0 {
				continue
			}
			memberPath := append(slices.Clone(path), child.name)
			form := withoutMemberMetadata(base, memberPath)
			form.omitted = slices.DeleteFunc(form.omitted, func(o omittedCandidate) bool {
				return slices.Equal(o.parent, path) && o.name == child.name
			})
			form = withMember(form, child.name, variant)
			form.choices = append(form.choices, pointer(memberPath))
			forms = append(forms, form)
		}
	}
	return distinctShapes(forms), nil
}

func (w *walk) omittedValue(child schema, sample any, path []string) (any, error) {
	probe := walk{document: w.document, active: maps.Clone(w.active), expand: false, valid: w.valid, seedPath: w.seedPath}
	built, err := probe.build(child, sample, path)
	if err != nil {
		return nil, err
	}
	if len(built) == 0 {
		return nil, fmt.Errorf("%s: optional member has no finite witness", pointer(path))
	}
	return built[0].value, nil
}

func (w *walk) recursive(child schema) bool {
	ref := text(child["$ref"])
	return ref != "" && w.active[ref] > 0
}

func (w *walk) buildArray(stated schema, sample any, path []string) ([]shape, error) {
	count := integer(stated["minItems"])
	if w.whole && len(array(sample)) > 0 {
		count = max(count, 1)
	}
	unique := stated["uniqueItems"] == true
	base := shape{value: []any{}}
	type indexedVariant struct {
		index int
		form  shape
	}
	var variants []indexedVariant
	element := *w
	element.everyArm = w.everyArm || (unique && !w.expand)
	for index := range count {
		child, err := arrayItem(stated, index)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pointer(path), err)
		}
		built, err := element.build(child, itemSample(sample, index), append(slices.Clone(path), strconv.Itoa(index)))
		if err != nil {
			return nil, err
		}
		chosen := built[0]
		if unique && containsValue(base.value.([]any), chosen.value) {
			distinct, err := w.distinctItem(child, base.value.([]any), built[1:])
			if err != nil {
				return nil, fmt.Errorf("%s/%d: uniqueItems cannot be inhabited: %w", pointer(path), index, err)
			}
			chosen = distinct
		}
		base = withItem(base, chosen)
		for _, form := range built[1:] {
			form.choices = append(form.choices, pointer(append(slices.Clone(path), strconv.Itoa(index))))
			variants = append(variants, indexedVariant{index: index, form: form})
		}
	}
	forms := []shape{base}
	if !w.expand && (!w.everyArm || count == 0) {
		return forms, nil
	}
	if count == 0 {
		if maximum, held := stated["maxItems"]; held && integer(maximum) == 0 {
			return forms, nil
		}
		child, err := arrayItem(stated, 0)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pointer(path), err)
		}
		built, err := w.build(child, itemSample(sample, 0), append(slices.Clone(path), "0"))
		if err != nil {
			return nil, err
		}
		for _, childForm := range built {
			form := withItem(base, childForm)
			form.choices = append(form.choices, pointer(append(slices.Clone(path), "0")))
			forms = append(forms, form)
		}
	} else {
		for _, variant := range variants {
			items := slices.Clone(base.value.([]any))
			items[variant.index] = variant.form.value
			if unique && hasDuplicates(items) {
				continue
			}
			form := withoutMemberMetadata(base, append(slices.Clone(path), strconv.Itoa(variant.index)))
			form.value = items
			form.objects = append(form.objects, variant.form.objects...)
			form.choices = append(form.choices, variant.form.choices...)
			form.omitted = append(form.omitted, variant.form.omitted...)
			mergePathValues(&form, variant.form.pathValues)
			forms = append(forms, form)
		}
	}
	return distinctShapes(forms), nil
}

func (w *walk) distinctItem(raw schema, existing []any, alternates []shape) (shape, error) {
	for _, alt := range alternates {
		if !containsValue(existing, alt.value) {
			return alt, nil
		}
	}
	stated, err := resolve(w.document, raw)
	if err != nil {
		return shape{}, err
	}
	if enum := array(stated["enum"]); len(enum) > 0 {
		for _, v := range enum {
			if !containsValue(existing, v) && (w.valid == nil || w.valid(stated, v) == nil) {
				return shape{value: v}, nil
			}
		}
		return shape{}, fmt.Errorf("enum exhausted")
	}
	switch schemaType(stated) {
	case "boolean":
		for _, v := range []any{false, true} {
			if !containsValue(existing, v) && (w.valid == nil || w.valid(stated, v) == nil) {
				return shape{value: v}, nil
			}
		}
	case "integer", "number":
		start := int(max(0.0, number(stated["minimum"])))
		for offset := range 64 {
			candidate := json.Number(strconv.Itoa(start + offset))
			if !containsValue(existing, candidate) && (w.valid == nil || w.valid(stated, candidate) == nil) {
				return shape{value: candidate}, nil
			}
		}
	case "string", "":
		for offset := 1; offset <= 64; offset++ {
			candidate := "x" + strconv.Itoa(offset)
			for len([]rune(candidate)) < integer(stated["minLength"]) {
				candidate += "x"
			}
			if !containsValue(existing, candidate) && (w.valid == nil || w.valid(stated, candidate) == nil) {
				return shape{value: candidate}, nil
			}
		}
	}
	return shape{}, fmt.Errorf("no distinct value for %s", schemaType(stated))
}

func containsValue(items []any, target any) bool {
	return slices.ContainsFunc(items, func(v any) bool { return sameValue(v, target) })
}

func hasDuplicates(items []any) bool {
	for i := range items {
		for j := i + 1; j < len(items); j++ {
			if sameValue(items[i], items[j]) {
				return true
			}
		}
	}
	return false
}

func arrayItem(stated schema, index int) (schema, error) {
	if prefix := array(stated["prefixItems"]); index < len(prefix) {
		return object(prefix[index]), nil
	}
	if items, held := stated["items"]; held {
		if items == false {
			return nil, fmt.Errorf("array element %d is forbidden", index)
		}
		if items == true {
			return schema{}, nil
		}
		return object(items), nil
	}
	return schema{}, nil
}

func itemSample(sample any, index int) any {
	if values, ok := sample.([]any); ok && index < len(values) {
		return values[index]
	}
	return nil
}

func withMember(parent shape, name string, child shape) shape {
	parent.value = maps.Clone(parent.value.(map[string]any))
	parent.value.(map[string]any)[name] = child.value
	parent.objects = append(slices.Clone(parent.objects), child.objects...)
	parent.choices = append(slices.Clone(parent.choices), child.choices...)
	parent.omitted = append(slices.Clone(parent.omitted), child.omitted...)
	mergePathValues(&parent, child.pathValues)
	return parent
}

func withItem(parent, child shape) shape {
	parent.value = append(slices.Clone(parent.value.([]any)), child.value)
	parent.objects = append(slices.Clone(parent.objects), child.objects...)
	parent.choices = append(slices.Clone(parent.choices), child.choices...)
	parent.omitted = append(slices.Clone(parent.omitted), child.omitted...)
	mergePathValues(&parent, child.pathValues)
	return parent
}

func mergePathValues(target *shape, extra map[string]string) {
	if len(extra) == 0 {
		return
	}
	target.pathValues = maps.Clone(target.pathValues)
	if target.pathValues == nil {
		target.pathValues = map[string]string{}
	}
	maps.Copy(target.pathValues, extra)
}

func withoutMemberMetadata(parent shape, path []string) shape {
	parent.objects = slices.DeleteFunc(slices.Clone(parent.objects), func(place objectPlace) bool {
		return slices.Equal(place.path, path) || (len(place.path) > len(path) && slices.Equal(place.path[:len(path)], path))
	})
	parent.omitted = slices.DeleteFunc(slices.Clone(parent.omitted), func(o omittedCandidate) bool {
		return slices.Equal(o.parent, path) || (len(o.parent) > len(path) && slices.Equal(o.parent[:len(path)], path))
	})
	parent.choices = slices.Clone(parent.choices)
	return parent
}

func shapeIdentity(form shape) string {
	var pathPart strings.Builder
	for _, key := range slices.Sorted(maps.Keys(form.pathValues)) {
		pathPart.WriteString(key + "=" + form.pathValues[key] + ";")
	}
	return string(marshal(form.value)) + "\x00" + pathPart.String() + "\x00" + strings.Join(form.choices, " ")
}

func distinctShapes(forms []shape) []shape {
	var out []shape
	seen := map[string]bool{}
	for _, form := range forms {
		identity := shapeIdentity(form)
		if !seen[identity] {
			out = append(out, form)
			seen[identity] = true
		}
	}
	return out
}

func (w *walk) structural(raw schema, seen map[string]bool) bool {
	if ref := text(raw["$ref"]); ref != "" {
		if seen[ref] {
			return false
		}
		seen[ref] = true
	}
	stated, err := resolve(w.document, raw)
	if err != nil {
		return true
	}
	if kind := schemaType(stated); kind == "object" || kind == "array" {
		return true
	}
	for _, key := range []string{"allOf", "oneOf", "anyOf"} {
		if len(array(stated[key])) > 0 {
			return true
		}
	}
	return false
}

func sameValue(left, right any) bool { return bytes.Equal(marshal(left), marshal(right)) }
