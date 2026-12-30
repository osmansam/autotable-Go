package services

// Template functions that work on lists already held by a workflow. Without them
// an author must send the list back to Mongo as pipeline literals and read the
// result again, which costs two more transfers of the same data.
//
// A missing list resolves to null, so default(...) can supply a fallback, and a
// missing list of values matches nothing.

// workflowPluck collects the scalar values at the given paths of every item.
func workflowPluck(value interface{}, paths []string) (interface{}, bool) {
	items, ok := workflowInterfaceSlice(value)
	if !ok || len(paths) == 0 {
		return nil, false
	}
	values := make([]interface{}, 0, len(items)*len(paths))
	for _, item := range items {
		for _, path := range paths {
			if found, ok := workflowPathValue(item, path); ok {
				if _, scalar := workflowJoinKey(found); scalar {
					values = append(values, found)
				}
			}
		}
	}
	return values, true
}

type workflowFieldValues struct {
	field  string
	values map[string]struct{}
}

func newWorkflowFieldValues(field string, values interface{}) (workflowFieldValues, bool) {
	items, ok := workflowInterfaceSlice(values)
	if field == "" || (!ok && values != nil) {
		return workflowFieldValues{}, false
	}
	allowed := make(map[string]struct{}, len(items))
	for _, item := range items {
		if key, scalar := workflowJoinKey(item); scalar {
			allowed[key] = struct{}{}
		}
	}
	return workflowFieldValues{field: field, values: allowed}, true
}

// workflowFilterAny keeps the items matching at least one field/values pair,
// once each and in their original order.
func workflowFilterAny(value interface{}, matches []workflowFieldValues) (interface{}, bool) {
	items, ok := workflowInterfaceSlice(value)
	if !ok || len(matches) == 0 {
		return nil, false
	}
	kept := make([]interface{}, 0)
	for _, item := range items {
		for _, match := range matches {
			found, _ := workflowPathValue(item, match.field)
			key, scalar := workflowJoinKey(found)
			if _, allowed := match.values[key]; scalar && allowed {
				kept = append(kept, item)
				break
			}
		}
	}
	return kept, true
}

// workflowKeyBy turns a list into an object keyed by a string field. Like
// $arrayToObject, the last item wins when a key repeats.
func workflowKeyBy(value interface{}, field string) (interface{}, bool) {
	items, ok := workflowInterfaceSlice(value)
	if !ok || field == "" {
		return nil, false
	}
	keyed := make(map[string]interface{}, len(items))
	for _, item := range items {
		found, _ := workflowPathValue(item, field)
		key, ok := found.(string)
		if !ok {
			return nil, false
		}
		keyed[key] = item
	}
	return keyed, true
}

func resolveWorkflowListFunction(name string, args []string, payload workflowExecutionPayload) (interface{}, bool) {
	if len(args) < 2 {
		return nil, false
	}
	resolved := make([]interface{}, len(args))
	for index, arg := range args {
		// An unresolved reference stays nil.
		resolved[index], _ = resolveWorkflowExpressionArg(arg, payload)
	}
	if _, ok := workflowInterfaceSlice(resolved[0]); !ok {
		return nil, true
	}
	switch name {
	case "pluck":
		paths := make([]string, 0, len(resolved)-1)
		for _, value := range resolved[1:] {
			path, ok := value.(string)
			if !ok || path == "" {
				return nil, false
			}
			paths = append(paths, path)
		}
		return workflowPluck(resolved[0], paths)
	case "keyBy":
		field, ok := resolved[1].(string)
		if !ok || len(resolved) != 2 {
			return nil, false
		}
		return workflowKeyBy(resolved[0], field)
	case "filterAny":
		if len(resolved)%2 != 1 {
			return nil, false
		}
		matches := make([]workflowFieldValues, 0, len(resolved)/2)
		for index := 1; index < len(resolved); index += 2 {
			field, _ := resolved[index].(string)
			match, ok := newWorkflowFieldValues(field, resolved[index+1])
			if !ok {
				return nil, false
			}
			matches = append(matches, match)
		}
		return workflowFilterAny(resolved[0], matches)
	}
	return nil, false
}
