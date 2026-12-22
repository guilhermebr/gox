package postgres_test

import (
	"encoding/json"
	"testing"

	"github.com/guilhermebr/gox/postgres"
)

type shipping struct {
	Method string   `json:"method"`
	Cost   int64    `json:"costCents"`
	Tags   []string `json:"tags,omitempty"`
}

func TestJSONBScan(t *testing.T) {
	var c postgres.JSONB[shipping]
	if err := c.Scan([]byte(`{"method":"express","costCents":5000}`)); err != nil {
		t.Fatal(err)
	}
	if !c.Valid || c.V.Method != "express" || c.V.Cost != 5000 {
		t.Errorf("bytes: got %+v", c)
	}
	if err := c.Scan(`{"method":"pickup"}`); err != nil || c.V.Method != "pickup" || c.V.Cost != 0 {
		t.Errorf("text must replace the value, not merge into it: got %+v, %v", c, err)
	}
	if err := c.Scan(nil); err != nil || c.Valid || c.V.Method != "" {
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
	got, err := postgres.JSONBOf(shipping{Method: "express", Cost: 1}).Value()
	if err != nil || got != `{"method":"express","costCents":1}` {
		t.Errorf("got %v (%T), %v", got, got, err)
	}
	if got, err := (postgres.JSONB[shipping]{}).Value(); err != nil || got != nil {
		t.Errorf("not valid must write NULL: got %v, %v", got, err)
	}
	if got, _ := postgres.JSONBOf[map[string]int](nil).Value(); got != "null" {
		t.Errorf("a nil map is the JSON null, not SQL NULL: got %v", got)
	}
}

func TestJSONBInAResponse(t *testing.T) {
	type row struct {
		Shipping postgres.JSONB[shipping] `json:"shipping"`
	}
	out, err := json.Marshal([]row{{postgres.JSONBOf(shipping{Method: "express"})}, {}})
	if err != nil || string(out) != `[{"shipping":{"method":"express","costCents":0}},{"shipping":null}]` {
		t.Errorf("got %s, %v", out, err)
	}
	var back []row
	if err := json.Unmarshal(out, &back); err != nil || !back[0].Shipping.Valid || back[1].Shipping.Valid {
		t.Errorf("got %+v, %v", back, err)
	}
}
