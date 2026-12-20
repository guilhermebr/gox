package postgres

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"fmt"
)

// JSONB is a json or jsonb column read and written as a T, so a document
// column has a Go type instead of a map[string]any or raw bytes:
//
//	type coverage struct {
//		Carrier string `json:"carrier"`
//		Limit   int64  `json:"limitCents"`
//	}
//
//	var c postgres.JSONB[coverage]
//	err := tx.QueryRow(ctx, "SELECT coverage FROM policies WHERE id = $1", id).Scan(&c)
//	if c.Valid { use(c.V) }
//
//	_, err = tx.Exec(ctx, "UPDATE policies SET coverage = $1 WHERE id = $2", postgres.JSONBOf(cov), id)
//
// A SQL NULL scans as Valid false and a JSONB that is not Valid writes
// NULL, like sql.Null. Keys of the document that T has no field for are
// dropped on the next write: give T a field for everything the column
// holds, or keep the column a json.RawMessage. For a document whose keys
// may each be absent, null or set, make T's fields opt.Optional.
type JSONB[T any] struct {
	V     T
	Valid bool // false for SQL NULL
}

// JSONBOf returns a valid JSONB holding v. A nil map, slice or pointer is
// still a document: it is written as the JSON null, not as SQL NULL.
func JSONBOf[T any](v T) JSONB[T] { return JSONB[T]{V: v, Valid: true} }

// Scan reads the column: NULL as not Valid, a document into V.
func (j *JSONB[T]) Scan(src any) error {
	var raw []byte
	switch s := src.(type) {
	case nil:
		*j = JSONB[T]{}
		return nil
	case []byte:
		raw = s
	case string:
		raw = []byte(s)
	default:
		return fmt.Errorf("postgres: JSONB cannot scan a %T: the column must be json or jsonb", src)
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("postgres: JSONB: the column does not hold a %T: %w", v, err)
	}
	*j = JSONB[T]{V: v, Valid: true}
	return nil
}

// Value writes the argument: NULL when not Valid, V as a document
// otherwise.
func (j JSONB[T]) Value() (driver.Value, error) {
	if !j.Valid {
		return nil, nil
	}
	raw, err := json.Marshal(j.V)
	if err != nil {
		return nil, fmt.Errorf("postgres: JSONB: %w", err)
	}
	// Text, not bytes: a []byte argument is sent as bytea under the simple
	// protocol.
	return string(raw), nil
}

// MarshalJSON writes V, or null when not Valid, so a JSONB can sit in a
// response struct.
func (j JSONB[T]) MarshalJSON() ([]byte, error) {
	if !j.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(j.V)
}

// UnmarshalJSON reads null as not Valid and anything else into V.
func (j *JSONB[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*j = JSONB[T]{}
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*j = JSONB[T]{V: v, Valid: true}
	return nil
}
