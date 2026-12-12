package audit

import (
	"encoding/json"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// maxChangeBytes bounds hugr.change: it is cut at whole fields, the last entry saying how many were left out.
const maxChangeBytes = 4096

// FieldChange is one changed field: its dotted path and its old and new values (nil: absent).
type FieldChange struct {
	Field string
	Old   any
	New   any
}

// Change is the changed fields of a resource, in the order of their paths.
type Change []FieldChange

// Diff is the change between two objects' JSON forms, field by field: nested objects by their dotted paths, a list
// as one value. Either may be nil (a create, a delete). The resources hold names and sizes, never a credential (spec
// 001), so their fields go on a record as they are.
func Diff(old, new any) Change {
	before, after := map[string]any{}, map[string]any{}
	flatten("", asMap(old), before)
	flatten("", asMap(new), after)
	fields := map[string]bool{}
	for k := range before {
		fields[k] = true
	}
	for k := range after {
		fields[k] = true
	}
	var change Change
	for field := range fields {
		o, n := before[field], after[field]
		if !reflect.DeepEqual(o, n) {
			change = append(change, FieldChange{Field: field, Old: o, New: n})
		}
	}
	sort.Slice(change, func(i, j int) bool { return change[i].Field < change[j].Field })
	return change
}

func asMap(v any) map[string]any {
	if v == nil || (reflect.ValueOf(v).Kind() == reflect.Pointer && reflect.ValueOf(v).IsNil()) {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	return m
}

func flatten(prefix string, m map[string]any, out map[string]any) {
	for k, v := range m {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if nested, ok := v.(map[string]any); ok {
			// an empty object is no field: {} and absent are the same
			flatten(path, nested, out)
			continue
		}
		out[path] = v
	}
}

// JSON is the change as `{"field": [old, new], ...}`, cut at whole fields to max bytes; a cut adds `"…": "<n> more"`.
func (c Change) JSON(max int) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range c {
		entry := entryJSON(f)
		// room for this entry, and for the note of the rest if it is not the last
		note := ""
		if i < len(c)-1 {
			note = moreJSON(len(c) - i - 1)
		}
		if b.Len()+len(entry)+1+len(note)+2 > max {
			if b.Len() > 1 {
				b.WriteByte(',')
			}
			b.WriteString(moreJSON(len(c) - i))
			b.WriteByte('}')
			return b.String()
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(entry)
	}
	b.WriteByte('}')
	return b.String()
}

func entryJSON(f FieldChange) string {
	key, _ := json.Marshal(f.Field)
	pair, err := json.Marshal([]any{f.Old, f.New})
	if err != nil {
		pair = []byte(`[null,null]`)
	}
	return string(key) + ":" + string(pair)
}

func moreJSON(n int) string {
	return `"…":"` + strconv.Itoa(n) + ` more"`
}
