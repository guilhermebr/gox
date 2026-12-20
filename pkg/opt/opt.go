// Package opt has Field, a value that tells "not sent", "sent as null"
// and "sent with a value" apart, and Set, which turns the fields a PATCH
// actually sent into the SET list of an UPDATE.
//
// Go's zero values and nil pointers give two states; a PATCH body and a
// sparse JSON column have three. A *string cannot say whether the caller
// left "note" out (keep it) or sent "note": null (clear it):
//
//	type patchOrder struct {
//		Note   opt.Field[string] `json:"note,omitzero"`
//		Amount opt.Field[int64]  `json:"amountCents,omitzero"`
//	}
//
//	var set opt.Set
//	opt.Put(&set, "note", in.Note)            // left out: no column; null: note = NULL
//	opt.Put(&set, "amount_cents", in.Amount)
//	if set.Empty() {
//		return gox.InvalidArgument("nothing to update")
//	}
//	assignments, args := set.SQL(2) // $1 is the id
//	_, err := tx.Exec(ctx, "UPDATE orders SET "+assignments+" WHERE id = $1", append([]any{id}, args...)...)
package opt

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type state uint8

const (
	missing state = iota // the zero value: the field was not sent
	null
	present
)

// Field is a T that may also be missing or null. The zero value is
// missing. As a JSON field it needs the omitzero tag option to be left out
// when missing (`json:"note,omitzero"`); without it a missing field is
// written as null. Decoding needs no tag: a key that is absent leaves the
// field missing, null makes it null.
type Field[T any] struct {
	value T
	state state
}

// Value returns a Field holding v.
func Value[T any](v T) Field[T] { return Field[T]{value: v, state: present} }

// Null returns a Field that was explicitly set to null.
func Null[T any]() Field[T] { return Field[T]{state: null} }

// FromPtr returns a value for a non-nil pointer and null for nil: the
// bridge from a nullable column or field read as *T.
func FromPtr[T any](p *T) Field[T] {
	if p == nil {
		return Null[T]()
	}
	return Value(*p)
}

// IsMissing reports whether nothing was sent: neither a value nor null.
func (o Field[T]) IsMissing() bool { return o.state == missing }

// IsNull reports whether null was sent.
func (o Field[T]) IsNull() bool { return o.state == null }

// HasValue reports whether a value was sent.
func (o Field[T]) HasValue() bool { return o.state == present }

// IsZero reports whether the Field is missing. It is what the omitzero
// JSON tag option asks, so a missing field is left out of the output.
func (o Field[T]) IsZero() bool { return o.state == missing }

// Get returns the value and true, or the zero T and false when the
// Field is missing or null.
func (o Field[T]) Get() (T, bool) { return o.value, o.state == present }

// Or returns the value, or def when the Field is missing or null.
func (o Field[T]) Or(def T) T {
	if o.state == present {
		return o.value
	}
	return def
}

// Ptr returns a pointer to a copy of the value, or nil when the Field
// is missing or null. It drops the difference between the two: use it for
// reads, not to apply a PATCH.
func (o Field[T]) Ptr() *T {
	if o.state != present {
		return nil
	}
	v := o.value
	return &v
}

// Apply writes a PATCH field to dst: a value is stored, null stores the
// zero T, missing leaves dst alone.
func (o Field[T]) Apply(dst *T) {
	switch o.state {
	case present:
		*dst = o.value
	case null:
		var zero T
		*dst = zero
	case missing:
	}
}

// ApplyPtr is Apply for a nullable target: a value is stored, null stores
// nil, missing leaves dst alone.
func (o Field[T]) ApplyPtr(dst **T) {
	switch o.state {
	case present:
		v := o.value
		*dst = &v
	case null:
		*dst = nil
	case missing:
	}
}

// MarshalJSON writes the value, or null when the Field is null or
// missing. Tag the field with omitzero to leave a missing one out.
func (o Field[T]) MarshalJSON() ([]byte, error) {
	if o.state != present {
		return []byte("null"), nil
	}
	return json.Marshal(o.value)
}

// UnmarshalJSON reads null as null and anything else as a value. The
// decoder only calls it for a key that is in the document, which is what
// leaves an absent key missing.
func (o *Field[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*o = Null[T]()
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*o = Value(v)
	return nil
}

// Scan reads a database column: NULL becomes null, anything else a value
// converted the way database/sql converts it for a T (a T that is itself a
// sql.Scanner scans itself). A column is never missing. database/sql has
// no conversion for a slice, a map or a plain struct, so a Field of one
// fails to scan: read such a column into a *T and wrap it with FromPtr.
func (o *Field[T]) Scan(src any) error {
	var n sql.Null[T]
	if err := n.Scan(src); err != nil {
		return err
	}
	if !n.Valid {
		*o = Null[T]()
		return nil
	}
	*o = Value(n.V)
	return nil
}

// Value writes a query argument: the value, or NULL when the Field is
// null or missing. To leave a missing field out of an UPDATE, build the
// statement with Set. It converts the way database/sql does, which refuses
// a slice, a map and a struct that is not a driver.Valuer: a Field of one
// is an error as an argument. Pass o.Ptr() for those, or go through Put,
// which hands the driver the value itself.
func (o Field[T]) Value() (driver.Value, error) {
	if o.state != present {
		return nil, nil
	}
	return driver.DefaultParameterConverter.ConvertValue(o.value)
}

// Set is the SET list of a partial UPDATE: the columns to write and their
// values, in the order they were added. The zero value is ready to use.
type Set struct {
	columns []string
	values  []any
}

// Put adds column to the set when o was sent: its value, or NULL when it
// was sent as null. A missing o adds nothing, which is what keeps the
// column untouched. It is a function because Go methods cannot have type
// parameters.
func Put[T any](s *Set, column string, o Field[T]) {
	switch o.state {
	case present:
		s.Add(column, o.value)
	case null:
		s.Add(column, nil)
	case missing:
	}
}

// Add adds a column that is always written, such as updated_at or the
// acting user. The column name goes into the statement as written, so it
// must come from the program, never from a request: Add panics on a name
// that is not a plain identifier. That includes a qualified one
// ("orders.note"): PostgreSQL does not take a table name on the left of
// SET.
func (s *Set) Add(column string, value any) {
	if !identifier(column, false) {
		panic(fmt.Sprintf("opt: Set column %q is not a plain SQL identifier: pass an unqualified column name from the program, never request input", column))
	}
	s.columns = append(s.columns, column)
	s.values = append(s.values, value)
}

// Empty reports whether no column was added: the PATCH sent nothing this
// statement writes, and an UPDATE built from the set would not be valid SQL.
func (s *Set) Empty() bool { return len(s.columns) == 0 }

// Len returns the number of columns in the set.
func (s *Set) Len() int { return len(s.columns) }

// Columns returns the column names, in the order they were added.
func (s *Set) Columns() []string { return append([]string(nil), s.columns...) }

// Values returns the values, in the order of Columns.
func (s *Set) Values() []any { return append([]any(nil), s.values...) }

// SQL returns the assignments ("note = $2, amount_cents = $3") numbered
// from first, and their arguments. It returns "" for an empty set.
func (s *Set) SQL(first int) (string, []any) {
	var b strings.Builder
	for i, c := range s.columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(c)
		b.WriteString(" = $")
		b.WriteString(strconv.Itoa(first + i))
	}
	return b.String(), s.Values()
}

// identifier reports whether s is an unquoted SQL identifier. With
// qualified it may carry its table ("orders.note").
func identifier(s string, qualified bool) bool {
	if s == "" {
		return false
	}
	start := true
	for _, r := range s {
		switch {
		case r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			start = false
		case r >= '0' && r <= '9' && !start:
		case r == '.' && qualified && !start:
			start = true
		default:
			return false
		}
	}
	return !start
}

// From reads an optional field of a server generated by ogen (OptString,
// OptInt64, ...): a value when it was sent, missing otherwise.
func From[T any](o interface{ Get() (T, bool) }) Field[T] {
	if v, ok := o.Get(); ok {
		return Value(v)
	}
	return Field[T]{}
}

// FromNil reads an optional nullable field of a server generated by ogen
// (OptNilString, ...), keeping all three states.
func FromNil[T any](o interface {
	Get() (T, bool)
	IsSet() bool
	IsNull() bool
},
) Field[T] {
	switch {
	case !o.IsSet():
		return Field[T]{}
	case o.IsNull():
		return Null[T]()
	}
	v, _ := o.Get()
	return Value(v)
}

// To writes the field into an optional field generated by ogen (pass &resp.Note):
// a value is set, missing is left unset. Such a field cannot hold null, so
// null is left unset too; for a nullable field use ToNil.
func (o Field[T]) To(dst interface {
	SetTo(T)
	Reset()
},
) {
	if o.state == present {
		dst.SetTo(o.value)
		return
	}
	dst.Reset()
}

// ToNil writes the field into an optional nullable field generated by ogen (pass
// &resp.Note), keeping all three states.
func (o Field[T]) ToNil(dst interface {
	SetTo(T)
	SetToNull()
	Reset()
},
) {
	switch o.state {
	case present:
		dst.SetTo(o.value)
	case null:
		dst.SetToNull()
	case missing:
		dst.Reset()
	}
}

// Merge is a partial update of a JSON document column: the keys to write
// and the keys to remove. A PATCH over a jsonb column must not replace the
// document, which would drop every key the request did not mention; it
// merges. The merge is one level deep: a key whose value is itself an
// object is replaced whole, not merged key by key. The zero value is ready
// to use.
type Merge struct {
	set   map[string]any
	clear []string
}

// PutKey adds key to the merge when f was sent: a value is written, null
// removes the key from the document, missing leaves the key as it is. When
// the same key is put more than once, the last one that was sent decides.
func PutKey[T any](m *Merge, key string, f Field[T]) {
	switch f.state {
	case present:
		if m.set == nil {
			m.set = map[string]any{}
		}
		m.set[key] = f.value
		m.clear = slices.DeleteFunc(m.clear, func(k string) bool { return k == key })
	case null:
		delete(m.set, key)
		if !slices.Contains(m.clear, key) {
			m.clear = append(m.clear, key)
		}
	case missing:
	}
}

// Empty reports whether the merge changes nothing.
func (m *Merge) Empty() bool { return len(m.set) == 0 && len(m.clear) == 0 }

// Set returns the keys to write and their values.
func (m *Merge) Set() map[string]any { return maps.Clone(m.set) }

// Clear returns the keys to remove.
func (m *Merge) Clear() []string { return append([]string(nil), m.clear...) }

// SQL returns the PostgreSQL expression that applies the merge to a jsonb
// column, "(current || set) - clear", and its two arguments, numbered from
// first: the keys to write as a JSON document and the keys to remove as a
// text array. A NULL column is treated as an empty document. The column may
// be qualified ("orders.metadata"), which a statement that joins needs.
//
//	expr, args, err := merge.SQL("metadata", 2) // $1 is the id
//	_, err = tx.Exec(ctx, "UPDATE orders SET metadata = "+expr+" WHERE id = $1", append([]any{id}, args...)...)
//
// The column name goes into the statement as written and must come from the
// program: SQL panics on a name that is not a plain identifier.
func (m *Merge) SQL(column string, first int) (string, []any, error) {
	if !identifier(column, true) {
		panic(fmt.Sprintf("opt: Merge column %q is not a plain SQL identifier: pass a column name from the program, never request input", column))
	}
	set := m.set
	if set == nil {
		set = map[string]any{}
	}
	doc, err := json.Marshal(set)
	if err != nil {
		return "", nil, fmt.Errorf("opt: merge into %s: %w", column, err)
	}
	remove := m.clear
	if remove == nil {
		remove = []string{}
	}
	expr := fmt.Sprintf("(COALESCE(%s, '{}'::jsonb) || $%d::jsonb) - $%d::text[]", column, first, first+1)
	return expr, []any{string(doc), remove}, nil
}
