package opt_test

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/opt"
)

type patch struct {
	Note   opt.Field[string]   `json:"note,omitzero"`
	Amount opt.Field[int64]    `json:"amount,omitzero"`
	Tags   opt.Field[[]string] `json:"tags,omitzero"`
}

func TestUnmarshalTellsMissingNullAndValueApart(t *testing.T) {
	var p patch
	if err := json.Unmarshal([]byte(`{"note":null,"amount":7}`), &p); err != nil {
		t.Fatal(err)
	}
	if !p.Note.IsNull() || p.Note.IsMissing() || p.Note.HasValue() {
		t.Errorf("note: want null, got %+v", p.Note)
	}
	if v, ok := p.Amount.Get(); !ok || v != 7 {
		t.Errorf("amount: want 7, got %v %v", v, ok)
	}
	if !p.Tags.IsMissing() || p.Tags.IsNull() || p.Tags.HasValue() {
		t.Errorf("tags: want missing, got %+v", p.Tags)
	}
}

func TestUnmarshalRejectsTheWrongType(t *testing.T) {
	var p patch
	if err := json.Unmarshal([]byte(`{"amount":"seven"}`), &p); err == nil {
		t.Fatal("want an error for a string in an int64 field")
	}
}

func TestMarshalOmitsMissingAndWritesNull(t *testing.T) {
	p := patch{Note: opt.Null[string](), Amount: opt.Value[int64](7)}
	got, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"note":null,"amount":7}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestMarshalWithoutOmitzeroWritesMissingAsNull(t *testing.T) {
	got, err := json.Marshal(struct {
		Note opt.Field[string] `json:"note"`
	}{})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"note":null}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestAccessors(t *testing.T) {
	v := opt.Value("a")
	if v.Or("b") != "a" || opt.Null[string]().Or("b") != "b" || (opt.Field[string]{}).Or("b") != "b" {
		t.Error("Or")
	}
	if p := v.Ptr(); p == nil || *p != "a" {
		t.Error("Ptr of a value")
	}
	if opt.Null[string]().Ptr() != nil || (opt.Field[string]{}).Ptr() != nil {
		t.Error("Ptr of null or missing must be nil")
	}
	s := "x"
	if got := opt.FromPtr(&s); !got.HasValue() || got.Or("") != "x" {
		t.Error("FromPtr of a pointer")
	}
	if !opt.FromPtr[string](nil).IsNull() {
		t.Error("FromPtr(nil) must be null")
	}
}

func TestApplyWritesOnlyWhatWasSent(t *testing.T) {
	note := "old"
	var due *time.Time
	now := time.Now()
	due = &now

	opt.Field[string]{}.Apply(&note)
	if note != "old" {
		t.Errorf("missing must leave the target alone, got %q", note)
	}
	opt.Value("new").Apply(&note)
	if note != "new" {
		t.Errorf("value must be written, got %q", note)
	}
	opt.Null[string]().Apply(&note)
	if note != "" {
		t.Errorf("null must zero the target, got %q", note)
	}
	opt.Null[time.Time]().ApplyPtr(&due)
	if due != nil {
		t.Error("null must nil the pointer target")
	}
	opt.Value(now).ApplyPtr(&due)
	if due == nil || !due.Equal(now) {
		t.Error("value must set the pointer target")
	}
}

func TestScan(t *testing.T) {
	var s opt.Field[string]
	if err := s.Scan(nil); err != nil || !s.IsNull() {
		t.Errorf("NULL: got %+v, %v", s, err)
	}
	if err := s.Scan("hello"); err != nil || s.Or("") != "hello" {
		t.Errorf("text: got %+v, %v", s, err)
	}
	var n opt.Field[int64]
	if err := n.Scan(int64(4)); err != nil || n.Or(0) != 4 {
		t.Errorf("int: got %+v, %v", n, err)
	}
	var ts opt.Field[sql.NullTime] // a T that is itself a Scanner
	now := time.Now()
	if err := ts.Scan(now); err != nil || !ts.Or(sql.NullTime{}).Time.Equal(now) {
		t.Errorf("scanner: got %+v, %v", ts, err)
	}
	if err := n.Scan("not a number"); err == nil {
		t.Error("want an error for text in an int64")
	}
}

func TestValue(t *testing.T) {
	for name, tc := range map[string]struct {
		in   driver.Valuer
		want driver.Value
	}{
		"missing": {opt.Field[string]{}, nil},
		"null":    {opt.Null[string](), nil},
		"value":   {opt.Value("a"), "a"},
		"int":     {opt.Value(3), int64(3)},
	} {
		got, err := tc.in.Value()
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v (%T), %v; want %v", name, got, got, err, tc.want)
		}
	}
}

func TestSetCollectsOnlyTheFieldsThatWereSent(t *testing.T) {
	var p patch
	if err := json.Unmarshal([]byte(`{"note":null,"amount":7}`), &p); err != nil {
		t.Fatal(err)
	}
	var set opt.Set
	opt.Put(&set, "note", p.Note)
	opt.Put(&set, "amount_cents", p.Amount)
	opt.Put(&set, "tags", p.Tags)
	set.Add("updated_by", "u1")

	if set.Empty() || set.Len() != 3 {
		t.Fatalf("want 3 columns, got %d", set.Len())
	}
	if want := []string{"note", "amount_cents", "updated_by"}; !reflect.DeepEqual(set.Columns(), want) {
		t.Errorf("columns: got %v, want %v", set.Columns(), want)
	}
	if want := []any{nil, int64(7), "u1"}; !reflect.DeepEqual(set.Values(), want) {
		t.Errorf("values: got %#v, want %#v", set.Values(), want)
	}
	sqlText, args := set.SQL(2)
	if want := "note = $2, amount_cents = $3, updated_by = $4"; sqlText != want {
		t.Errorf("sql: got %q, want %q", sqlText, want)
	}
	if len(args) != 3 {
		t.Errorf("args: got %d", len(args))
	}
}

func TestSetIsEmptyWhenNothingWasSent(t *testing.T) {
	var set opt.Set
	opt.Put(&set, "note", opt.Field[string]{})
	if !set.Empty() {
		t.Error("want an empty set")
	}
	if s, args := set.SQL(1); s != "" || len(args) != 0 {
		t.Errorf("got %q %v", s, args)
	}
}

func TestSetPanicsOnAColumnThatIsNotAnIdentifier(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("want a panic for a column name carrying SQL")
		}
	}()
	var set opt.Set
	set.Add("note = 'x'; --", 1)
}

// optNil and optPlain have the methods ogen generates for OptNilString and
// OptString.
type optNil struct {
	v         string
	set, null bool
}

func (o optNil) Get() (string, bool) { return o.v, o.set && !o.null }
func (o optNil) IsSet() bool         { return o.set }
func (o optNil) IsNull() bool        { return o.null }
func (o *optNil) SetTo(v string)     { *o = optNil{v: v, set: true} }
func (o *optNil) SetToNull()         { *o = optNil{set: true, null: true} }
func (o *optNil) Reset()             { *o = optNil{} }

type optPlain struct {
	v   int64
	set bool
}

func (o optPlain) Get() (int64, bool) { return o.v, o.set }
func (o *optPlain) SetTo(v int64)     { *o = optPlain{v: v, set: true} }
func (o *optPlain) Reset()            { *o = optPlain{} }

func TestGeneratedOptionalFieldsConvertBothWays(t *testing.T) {
	if f := opt.FromNil(optNil{}); !f.IsMissing() {
		t.Errorf("unset: got %+v", f)
	}
	if f := opt.FromNil(optNil{set: true, null: true}); !f.IsNull() {
		t.Errorf("null: got %+v", f)
	}
	if f := opt.FromNil(optNil{v: "a", set: true}); f.Or("") != "a" {
		t.Errorf("value: got %+v", f)
	}
	if f := opt.From(optPlain{v: 3, set: true}); f.Or(0) != 3 {
		t.Errorf("plain value: got %+v", f)
	}
	if f := opt.From(optPlain{}); !f.IsMissing() {
		t.Errorf("plain unset: got %+v", f)
	}

	var n optNil
	opt.Value("a").ToNil(&n)
	if n != (optNil{v: "a", set: true}) {
		t.Errorf("ToNil value: %+v", n)
	}
	opt.Null[string]().ToNil(&n)
	if !n.set || !n.null {
		t.Errorf("ToNil null: %+v", n)
	}
	opt.Field[string]{}.ToNil(&n)
	if n.set {
		t.Errorf("ToNil missing: %+v", n)
	}
	p := optPlain{v: 1, set: true}
	opt.Null[int64]().To(&p)
	if p.set {
		t.Errorf("To null must leave the field unset: %+v", p)
	}
	opt.Value[int64](9).To(&p)
	if p != (optPlain{v: 9, set: true}) {
		t.Errorf("To value: %+v", p)
	}
}

func TestMergeWritesSentKeysAndRemovesNullOnes(t *testing.T) {
	var m opt.Merge
	if !m.Empty() {
		t.Error("the zero merge must be empty")
	}
	opt.PutKey(&m, "carrier", opt.Value("acme"))
	opt.PutKey(&m, "limitCents", opt.Null[int64]())
	opt.PutKey(&m, "tags", opt.Field[[]string]{})

	expr, args, err := m.SQL("coverage", 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := "(COALESCE(coverage, '{}'::jsonb) || $2::jsonb) - $3::text[]"; expr != want {
		t.Errorf("got %q, want %q", expr, want)
	}
	if want := []any{`{"carrier":"acme"}`, []string{"limitCents"}}; !reflect.DeepEqual(args, want) {
		t.Errorf("args: got %#v, want %#v", args, want)
	}
	if m.Empty() || len(m.Set()) != 1 || len(m.Clear()) != 1 {
		t.Errorf("got set %v clear %v", m.Set(), m.Clear())
	}
}

func TestValueAndScanRefuseWhatDatabaseSQLCannotConvert(t *testing.T) {
	if _, err := opt.Value([]string{"a"}).Value(); err == nil {
		t.Error("Value: a slice is not a driver value, want an error")
	}
	var tags opt.Field[[]string]
	if err := tags.Scan("{a}"); err == nil {
		t.Error("Scan: a slice is not a scan target database/sql converts, want an error")
	}
}

func TestSetPanicsOnAQualifiedColumn(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("want a panic: PostgreSQL refuses a table name on the left of SET")
		}
	}()
	var set opt.Set
	set.Add("orders.note", 1)
}

func TestMergeAcceptsAQualifiedColumn(t *testing.T) {
	var m opt.Merge
	opt.PutKey(&m, "carrier", opt.Value("acme"))
	expr, _, err := m.SQL("policies.coverage", 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "(COALESCE(policies.coverage, '{}'::jsonb) || $1::jsonb) - $2::text[]"; expr != want {
		t.Errorf("got %q, want %q", expr, want)
	}
}

func TestMergeKeepsTheLastWriteToAKey(t *testing.T) {
	var m opt.Merge
	opt.PutKey(&m, "carrier", opt.Value("acme"))
	opt.PutKey(&m, "carrier", opt.Null[string]())
	opt.PutKey(&m, "carrier", opt.Null[string]())
	opt.PutKey(&m, "limitCents", opt.Null[int64]())
	opt.PutKey(&m, "limitCents", opt.Value(int64(500)))

	if want := map[string]any{"limitCents": int64(500)}; !reflect.DeepEqual(m.Set(), want) {
		t.Errorf("set: got %#v, want %#v", m.Set(), want)
	}
	if want := []string{"carrier"}; !reflect.DeepEqual(m.Clear(), want) {
		t.Errorf("clear: got %#v, want %#v", m.Clear(), want)
	}
}
