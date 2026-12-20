# PATCH a record: omitted, null and value are three things

A PATCH body has three states per field: left out (keep it), `null` (clear
it), a value (replace it). `opt.Field[T]` keeps them apart and `opt.Set`
turns the fields that were sent into the `SET` list.

```go path=main.go
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/opt"
	"github.com/guilhermebr/gox/postgres"
)

// orderPatch is the body of PATCH /orders/{id}. Without omitzero a missing
// field would be written back as null.
type orderPatch struct {
	Note        opt.Field[string] `json:"note,omitzero"`
	AmountCents opt.Field[int64]  `json:"amountCents,omitzero"`
}

func main() {
	a := gox.MustNew("shop",
		gox.HTTP(),
		postgres.Enable(),
		gox.WithAuth(authenticate),
	)
	db := postgres.From(a)

	a.HandleFunc("PATCH /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in orderPatch
		if err := gox.Decode(r, &in); err != nil {
			gox.Error(w, r, err)
			return
		}
		if amount, ok := in.AmountCents.Get(); in.AmountCents.IsNull() || (ok && amount < 1) {
			gox.Error(w, r, gox.InvalidArgument("amountCents must be at least 1").WithDetail("field", "amountCents"))
			return
		}

		var set opt.Set
		opt.Put(&set, "note", in.Note)                // left out: no column; null: note = NULL
		opt.Put(&set, "amount_cents", in.AmountCents) // left out: no column
		if set.Empty() {
			gox.Error(w, r, gox.InvalidArgument("the body changes nothing"))
			return
		}
		set.Add("updated_at", time.Now())

		// The assignments take $1..$n; the two conditions come after them.
		// Only column names written in this file reach the statement: every
		// value is an argument.
		ctx := r.Context()
		assignments, args := set.SQL(1)
		sql := fmt.Sprintf("UPDATE orders SET %s WHERE id = $%d AND org_id = $%d RETURNING id",
			assignments, set.Len()+1, set.Len()+2)
		args = append(args, r.PathValue("id"), organization(ctx))

		var id string
		err := db.QueryRow(ctx, sql, args...).Scan(&id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// Not there, or another organization's: the caller cannot tell.
			gox.Error(w, r, gox.NotFound("order %s", r.PathValue("id")))
		case err != nil:
			gox.Error(w, r, err)
		default:
			_ = gox.JSON(w, http.StatusOK, map[string]string{"id": id})
		}
	})

	if err := a.Run(); err != nil {
		os.Exit(1)
	}
}

type organizationKey struct{}

// organization is the organization of the verified caller. It comes from
// the token, never from the path, the query or the body.
func organization(ctx context.Context) string {
	org, _ := ctx.Value(organizationKey{}).(string)
	return org
}

// authenticate verifies the caller. Verify a real token here (gox/jwt, an
// identity provider).
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, ok := organizationOf(r.Header.Get("Authorization"))
		if !ok {
			gox.Error(w, r, gox.Unauthenticated("a valid token is required"))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), organizationKey{}, org)))
	})
}

func organizationOf(authorization string) (string, bool) {
	if authorization != "Bearer demo" {
		return "", false
	}
	return "org_1", true
}
```

- `{"note": null}` runs `UPDATE orders SET note = $1, updated_at = $2 WHERE id = $3 AND org_id = $4 RETURNING id` with a NULL note; `{"amountCents": 900}` does not mention `note` at all.
- A jsonb column is merged, not replaced: `opt.PutKey(&merge, "carrier", in.Carrier)` then `merge.SQL("coverage", 1)` gives `(COALESCE(coverage, '{}'::jsonb) || $1::jsonb) - $2::text[]`. The merge is one level deep: a key that holds an object is replaced whole.
- A body type a code generator wrote has its own optional types: read them with `opt.From(req.AmountCents)` and `opt.FromNil(req.Note)`.
- A column that holds a document is a `postgres.JSONB[T]` field in the row struct.
