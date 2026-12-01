package automation

import (
	"context"
	"errors"
	"testing"

	"github.com/knadh/listmonk/internal/forktest"
)

// A failed inner savepoint must not leave itself behind: the enclosing
// savepoint's rollback then undoes everything inside it, including what
// ran after the inner failure.
func TestNestedSavepoints(t *testing.T) {
	db := forktest.NewDB(t, true)
	ctx := context.Background()
	forktest.MustExec(t, db, `CREATE TABLE sp_test (v INT)`)
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	insert := func(v int) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO sp_test VALUES ($1)`, v)
		return err
	}
	fail := errors.New("fail")
	if err := insert(1); err != nil {
		t.Fatal(err)
	}
	err = savepoint(ctx, tx, func() error {
		if err := insert(2); err != nil {
			return err
		}
		// The inner failure is rolled back alone and swallowed.
		if err := savepoint(ctx, tx, func() error { _ = insert(3); return fail }); !errors.Is(err, fail) {
			t.Fatalf("inner: %v", err)
		}
		if err := insert(4); err != nil {
			return err
		}
		return fail
	})
	if !errors.Is(err, fail) {
		t.Fatalf("outer: %v", err)
	}
	// Then a successful one: it releases its own savepoint.
	if err := savepoint(ctx, tx, func() error { return insert(5) }); err != nil {
		t.Fatal(err)
	}
	var got []int
	if err := tx.SelectContext(ctx, &got, `SELECT v FROM sp_test ORDER BY v`); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != 5 {
		t.Fatalf("rows = %v, want [1 5]", got)
	}
}
