package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/engine"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
	"github.com/jedwards1230/anyctl/internal/transport"
)

const (
	maxPreviewFields = 60  // per list, the rest is counted
	maxPreviewValue  = 400 // characters of one value
)

// currentState compares a write with what is at its path now. Only the parts
// that matter for the write are returned, not the whole record.
type currentState struct {
	Known bool `json:"known"`
	// Reason says why the current value isn't known, for the person. The text
	// result adds detail, the technical cause.
	Reason string `json:"reason,omitempty"`
	detail string
	// Missing is set when the service says there is nothing at that path.
	Missing bool `json:"missing,omitempty"`
	// Label is the record's name, when it has a field that looks like one.
	Label string `json:"label,omitempty"`

	Changes   []fieldChange `json:"changes,omitempty"`   // fields the request sets to something else
	Unchanged int           `json:"unchanged,omitempty"` // fields the request sends as they are
	LeftOut   []string      `json:"left_out,omitempty"`  // PUT: fields with a value now that the request doesn't send
	Fields    []fieldValue  `json:"fields,omitempty"`    // DELETE: what is there now
	More      int           `json:"more,omitempty"`      // entries dropped from the lists above

	// Note qualifies the comparison. The text result has noteDetail instead.
	Note       string `json:"note,omitempty"`
	noteDetail string

	// Version changes when any current value above does.
	Version string `json:"version,omitempty"`
}

type fieldChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
	New   bool   `json:"new,omitempty"` // the record doesn't have the field now
}

type fieldValue struct {
	Field string `json:"field"`
	Value any    `json:"value"`
}

// Reasons a person reads: plain words, no methods, paths or status codes.
const (
	reasonNothingBefore = "There is no earlier value to compare with."
	reasonUnreadable    = "What is there now couldn't be read."
	reasonNotComparable = "This can't be compared with what is there now."
)

func unknown(reason, detail string, args ...any) currentState {
	return currentState{Reason: reason, detail: fmt.Sprintf(detail, args...)}
}

// readCurrent reads the record a write would change, if its path can be read
// back, and compares the two.
func readCurrent(ctx context.Context, req engine.Request, p *engine.Preview) currentState {
	hint := req.Command.Preview
	if p.JSONRPC {
		return unknown(reasonNothingBefore, "This is a method call, so there is no record to read back.")
	}
	switch readable := p.Method == http.MethodPut || p.Method == http.MethodPatch || p.Method == http.MethodDelete; {
	case hint.ReadBack != nil && !*hint.ReadBack:
		return unknown("The current value can't be shown for this.", "Reading it back is turned off in the manifest.")
	case hint.ReadBack == nil && !readable:
		return unknown(reasonNothingBefore, "A %s isn't read back.", p.Method)
	}

	body, err := engine.ReadCurrent(ctx, req)
	if err != nil {
		return unreadable(err)
	}
	now, err := decodeJSON(body)
	if err != nil {
		return unknown(reasonUnreadable, "The answer from this path isn't JSON.")
	}
	s := compare(p.Method, now, body, p.Body, hint.Unwrap)
	if s.Known && strings.Contains(p.URL, "?") {
		s.Note = "The current values may belong to another record. Check the exact request before you send it."
		s.noteDetail = "The current values were read without the query string of the request. If the query picks the record, they may be from another one."
	}
	return s
}

func unreadable(err error) currentState {
	var httpErr *transport.HTTPError
	var denied *pathdeny.DeniedError
	switch {
	case errors.As(err, &denied):
		return unknown("Reading what is there now isn't allowed.", "A deny rule blocks reading this path.")
	case errors.As(err, &httpErr) && (httpErr.Status == http.StatusNotFound || httpErr.Status == http.StatusGone):
		s := unknown("There is nothing there now.", "HTTP %d.", httpErr.Status)
		s.Missing = true
		return s
	case errors.As(err, &httpErr):
		return unknown(reasonUnreadable, "HTTP %d.", httpErr.Status)
	case agentsafety.Classify(err) == agentsafety.ExitAuth:
		return unknown(reasonUnreadable, "The credentials couldn't be resolved.")
	default:
		return unknown(reasonUnreadable, "The service may not be reachable.")
	}
}

// decodeJSON keeps numbers as written, so a long id isn't rounded.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func compare(method string, now any, nowBody []byte, sent, unwrap string) currentState {
	if unwrap != "" {
		inner, ok := lookup(now, unwrap)
		if !ok {
			return unknown(reasonUnreadable, "The answer has no %q in it, so the record wasn't found.", unwrap)
		}
		now = inner
	}
	if list, ok := now.([]any); ok {
		return unknown(fmt.Sprintf("This is a list of %d, not one record.", len(list)), "")
	}
	record, ok := now.(map[string]any)
	if !ok {
		return unknown(reasonNotComparable, "The answer from this path isn't a record.")
	}
	s := currentState{Known: true, Label: recordLabel(record)}
	version := sha256.New()
	note := func(field string, v any) {
		if !secretField.MatchString(lastSegment(field)) {
			_, _ = fmt.Fprintf(version, "%q=%s\n", field, jsonText(mask(v)))
		}
	}

	if method == http.MethodDelete {
		for _, k := range fieldOrder(nowBody, unwrap, record) {
			if !isScalar(record[k]) || record[k] == nil || record[k] == "" {
				continue
			}
			s.Fields = append(s.Fields, fieldValue{Field: k, Value: shown(k, record[k])})
			note(k, record[k])
		}
		s.More = capList(&s.Fields)
		s.Version = hex.EncodeToString(version.Sum(nil)[:8])
		return s
	}

	want, err := decodeJSON([]byte(sent))
	if err != nil {
		return unknown(reasonNotComparable, "The request body isn't JSON.")
	}
	if inner, ok := lookup(want, unwrap); ok && unwrap != "" {
		want = inner
	}
	fields, ok := want.(map[string]any)
	if !ok {
		return unknown(reasonNotComparable, "The request body isn't a record.")
	}
	shared := 0
	for k := range fields {
		if _, ok := record[k]; ok {
			shared++
		}
	}
	if len(fields) > 0 && shared == 0 {
		return unknown(reasonNotComparable, "What is at this path has none of the fields in the request.")
	}

	var walk func(prefix string, now, want map[string]any)
	walk = func(prefix string, now, want map[string]any) {
		for _, k := range sortedKeys(want) {
			field, to := prefix+k, want[k]
			from, has := now[k]
			fromMap, ok1 := from.(map[string]any)
			toMap, ok2 := to.(map[string]any)
			switch {
			case ok1 && ok2 && len(fromMap) > 0 && len(toMap) > 0:
				walk(field+".", fromMap, toMap)
			case has && sameValue(from, to):
				s.Unchanged++
				note(field, from)
			default:
				c := fieldChange{Field: field, To: cut(to), New: !has}
				if has {
					c.From = shown(field, from)
				}
				s.Changes = append(s.Changes, c)
				note(field, from)
			}
		}
		if method != http.MethodPut {
			return
		}
		for _, k := range sortedKeys(now) {
			if _, sent := want[k]; !sent && !blank(now[k]) {
				s.LeftOut = append(s.LeftOut, prefix+k)
				note(prefix+k, now[k])
			}
		}
	}
	walk("", record, fields)
	s.More = capList(&s.Changes) + capList(&s.LeftOut)
	s.Version = hex.EncodeToString(version.Sum(nil)[:8])
	return s
}

func capList[T any](list *[]T) int {
	extra := len(*list) - maxPreviewFields
	if extra <= 0 {
		return 0
	}
	*list = (*list)[:maxPreviewFields]
	return extra
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// lookup follows a dotted path of field names. An empty path is v itself.
func lookup(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	for seg := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[seg]; !ok {
			return nil, false
		}
	}
	return v, true
}

// fieldOrder returns the record's keys in the order the service sent them,
// which usually puts the telling ones first.
func fieldOrder(body []byte, unwrap string, record map[string]any) []string {
	raw := json.RawMessage(body)
	if unwrap != "" {
		for seg := range strings.SplitSeq(unwrap, ".") {
			var m map[string]json.RawMessage
			if json.Unmarshal(raw, &m) != nil {
				return sortedKeys(record)
			}
			raw = m[seg]
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return sortedKeys(record)
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return sortedKeys(record)
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return sortedKeys(record)
		}
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func isScalar(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return false
	}
	return true
}

// blank reports a value nobody would miss.
func blank(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

func sameValue(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		if x == y {
			return true
		}
		// 1 and 1.0 are the same; two long integers that round alike are not.
		if !strings.ContainsAny(string(x)+string(y), ".eE") {
			return false
		}
		fx, errX := x.Float64()
		fy, errY := y.Float64()
		return errX == nil && errY == nil && fx == fy
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if w, ok := y[k]; !ok || !sameValue(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, sameValue)
	}
	return a == b
}

// recordLabel finds the record's name, so the View can say what would change.
// An id is no name: the View says which kind of record it is instead.
func recordLabel(record map[string]any) string {
	for _, k := range []string{"name", "title", "label", "display_name", "displayName", "hostname", "slug"} {
		if v, ok := record[k].(string); ok && strings.TrimSpace(v) != "" {
			return cutText(v, 80)
		}
	}
	return ""
}

// secretField matches names of fields whose current value is a credential. The
// preview reads whole records, and nobody needs an old password to check a
// change.
var secretField = regexp.MustCompile(`(?i)(passw|passphrase|secret|token|credential|api_?-?key|private_?-?key|access_?-?key)`)

func lastSegment(field string) string { return field[strings.LastIndexByte(field, '.')+1:] }

// shown is a current value as it goes into the result.
func shown(field string, v any) any {
	if secretField.MatchString(lastSegment(field)) && !blank(v) {
		if _, isBool := v.(bool); !isBool {
			return "<redacted>"
		}
	}
	return cut(mask(v))
}

// mask hides credentials inside a nested value.
func mask(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if secretField.MatchString(k) && !blank(x) {
				out[k] = "<redacted>"
			} else {
				out[k] = mask(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = mask(x)
		}
		return out
	}
	return v
}

// cut keeps one huge value from swamping the preview.
func cut(v any) any {
	switch t := v.(type) {
	case string:
		return cutText(t, maxPreviewValue)
	case json.Number:
		// JavaScript would round a longer one.
		if len(t) > 15 && !strings.ContainsAny(string(t), ".eE") {
			return string(t)
		}
	case map[string]any, []any:
		if text := jsonText(t); len(text) > maxPreviewValue {
			return cutText(text, maxPreviewValue)
		}
	}
	return v
}

// jsonText prints a decoded JSON value, without the HTML escapes of
// json.Marshal ("<redacted>").
func jsonText(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // decoded JSON always encodes
	return strings.TrimSuffix(b.String(), "\n")
}

func cutText(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "… (" + strconv.Itoa(len(r)) + " characters)"
}

func (s currentState) text() string {
	if !s.Known {
		return strings.TrimSpace("Current value not known. "+s.Reason+" "+s.detail) + "\n"
	}
	var b strings.Builder
	if s.Label != "" {
		fmt.Fprintf(&b, "Record: %s\n", s.Label)
	}
	switch {
	case len(s.Fields) > 0:
		b.WriteString("There now:\n")
		for _, f := range s.Fields {
			fmt.Fprintf(&b, "  %s: %s\n", f.Field, jsonText(f.Value))
		}
	case len(s.Changes) > 0:
		b.WriteString("Changes:\n")
		for _, c := range s.Changes {
			if c.New {
				fmt.Fprintf(&b, "  %s: (not set) -> %s\n", c.Field, jsonText(c.To))
			} else {
				fmt.Fprintf(&b, "  %s: %s -> %s\n", c.Field, jsonText(c.From), jsonText(c.To))
			}
		}
	case s.Unchanged > 0:
		b.WriteString("The record already has every value in the request.\n")
	}
	if s.More > 0 {
		fmt.Fprintf(&b, "  and %d more\n", s.More)
	}
	if s.noteDetail != "" {
		b.WriteString(s.noteDetail + "\n")
	}
	if len(s.LeftOut) > 0 {
		fmt.Fprintf(&b, "Warning: the request leaves out %s. A PUT usually replaces the whole record, so they may be cleared.\n", strings.Join(s.LeftOut, ", "))
	}
	return b.String()
}
