package postgres_test

import (
	"encoding/json"
	"testing"

	"github.com/guilhermebr/gox/postgres"
)

type coverage struct {
	Carrier string   `json:"carrier"`
	Limit   int64    `json:"limitCents"`
	Tags    []string `json:"tags,omitempty"`
}

func TestJSONBScan(t *testing.T) {
	var c postgres.JSONB[coverage]
	if err := c.Scan([]byte(`{"carrier":"acme","limitCents":5000}`)); err != nil {
		t.Fatal(err)
	}
	if !c.Valid || c.V.Carrier != "acme" || c.V.Limit != 5000 {
		t.Errorf("bytes: got %+v", c)
	}
	if err := c.Scan(`{"carrier":"other"}`); err != nil || c.V.Carrier != "other" || c.V.Limit != 0 {
		t.Errorf("text must replace the value, not merge into it: got %+v, %v", c, err)
	}
	if err := c.Scan(nil); err != nil || c.Valid || c.V.Carrier != "" {
		t.Errorf("NULL: got %+v, %v", c, err)
	}
	if err := c.Scan(`["not","an","object"]`); err == nil {
		t.Error("want an error for a document of another shape")
	}
	if err := c.Scan(42); err == nil {
		t.Error("want an error for a column that is not json")
	}
}

func TestJSONBValue(t *testing.T) {
	got, err := postgres.JSONBOf(coverage{Carrier: "acme", Limit: 1}).Value()
	if err != nil || got != `{"carrier":"acme","limitCents":1}` {
		t.Errorf("got %v (%T), %v", got, got, err)
	}
	if got, err := (postgres.JSONB[coverage]{}).Value(); err != nil || got != nil {
		t.Errorf("not valid must write NULL: got %v, %v", got, err)
	}
	if got, _ := postgres.JSONBOf[map[string]int](nil).Value(); got != "null" {
		t.Errorf("a nil map is the JSON null, not SQL NULL: got %v", got)
	}
}

func TestJSONBInAResponse(t *testing.T) {
	type row struct {
		Coverage postgres.JSONB[coverage] `json:"coverage"`
	}
	out, err := json.Marshal([]row{{postgres.JSONBOf(coverage{Carrier: "acme"})}, {}})
	if err != nil || string(out) != `[{"coverage":{"carrier":"acme","limitCents":0}},{"coverage":null}]` {
		t.Errorf("got %s, %v", out, err)
	}
	var back []row
	if err := json.Unmarshal(out, &back); err != nil || !back[0].Coverage.Valid || back[1].Coverage.Valid {
		t.Errorf("got %+v, %v", back, err)
	}
}
