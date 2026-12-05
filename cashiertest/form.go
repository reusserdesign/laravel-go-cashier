package cashiertest

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// parseForm turns Stripe's bracketed form encoding, such as
// items[0][price]=price_basic, into nested maps. A map whose keys are all
// indexes becomes a slice.
func parseForm(values url.Values) map[string]any {
	root := map[string]any{}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		for _, value := range values[key] {
			setPath(root, splitKey(key), value)
		}
	}

	return normalize(root).(map[string]any)
}

// splitKey splits items[0][price] into items, 0 and price.
func splitKey(key string) []string {
	head, rest, found := strings.Cut(key, "[")
	parts := []string{head}
	if !found {
		return parts
	}
	for rest != "" {
		part, after, _ := strings.Cut(rest, "]")
		parts = append(parts, part)
		rest = strings.TrimPrefix(after, "[")
	}

	return parts
}

func setPath(node map[string]any, parts []string, value string) {
	for i, part := range parts {
		if part == "" {
			// expand[]=x: append under the next free index.
			part = strconv.Itoa(len(node))
		}
		if i == len(parts)-1 {
			node[part] = value

			return
		}
		child, ok := node[part].(map[string]any)
		if !ok {
			child = map[string]any{}
			node[part] = child
		}
		node = child
	}
}

// normalize turns maps keyed 0..n-1 into slices, recursively.
func normalize(value any) any {
	m, ok := value.(map[string]any)
	if !ok {
		return value
	}
	for key, child := range m {
		m[key] = normalize(child)
	}
	if len(m) == 0 {
		return m
	}
	list := make([]any, len(m))
	for key, child := range m {
		index, err := strconv.Atoi(key)
		if err != nil || index < 0 || index >= len(m) {
			return m
		}
		list[index] = child
	}

	return list
}

// str reads a string at path in a parsed form.
func str(form map[string]any, path ...string) string {
	value, _ := get(form, path...).(string)

	return value
}

// get reads the value at path in a parsed form.
func get(form map[string]any, path ...string) any {
	var current any = form
	for _, key := range path {
		switch node := current.(type) {
		case map[string]any:
			current = node[key]
		case []any:
			index, err := strconv.Atoi(key)
			if err != nil || index >= len(node) {
				return nil
			}
			current = node[index]
		default:
			return nil
		}
	}

	return current
}

// has reports whether path is set in a parsed form.
func has(form map[string]any, path ...string) bool {
	return get(form, path...) != nil
}

// list reads a list at path in a parsed form.
func list(form map[string]any, path ...string) []any {
	value, _ := get(form, path...).([]any)

	return value
}

func toInt(value any) int64 {
	switch v := value.(type) {
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)

		return n
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}

	return 0
}
