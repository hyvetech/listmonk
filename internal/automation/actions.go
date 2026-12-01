package automation

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/tags"
)

// Actor runs actions (internal/actions) for one subscriber in one brand:
// after a sequence step is sent, and when a rule fires. Every
// object is re-checked against the brand when the action runs, since it
// may have changed since the actions were saved; one failing action
// doesn't stop the others.
type Actor struct {
	db   *sqlx.DB
	tags *tags.Store
}

// NewActor returns an actor.
func NewActor(db *sqlx.DB, t *tags.Store) *Actor {
	return &Actor{db: db, tags: t}
}

// Run runs acts for subscriber subID in brand brandID, each in its own
// transaction. tagSource is the tag source ("sequence", "rule", "link"),
// via the enrollment origin, ref says what ran them (e.g. "step:12"). It
// returns the errors of failed actions.
func (a *Actor) Run(ctx context.Context, acts []actions.Action, brandID, subID int, tagSource, via, ref string) []error {
	var errs []error
	for _, act := range acts {
		err := func() error {
			tx, err := a.db.BeginTxx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := a.run(ctx, tx, act, brandID, subID, tagSource, via, ref, nil); err != nil {
				return err
			}
			return tx.Commit()
		}()
		// Not enrolling someone already in the sequence (or not eligible)
		// isn't a failure of a step's actions.
		if err != nil && !errors.Is(err, ErrCannotEnroll) {
			errs = append(errs, fmt.Errorf("%s: %w", act.Type, err))
		}
	}
	return errs
}

// runAll runs acts in tx, each in a savepoint, so one failing action is
// rolled back alone and doesn't stop the others. seqs are sequences the
// caller has locked (nil: each is locked when used). It returns the
// failed actions' errors, or a transient error that should fail the whole
// transaction.
func (a *Actor) runAll(ctx context.Context, tx *sqlx.Tx, acts []actions.Action, brandID, subID int, tagSource, via, ref string,
	seqs map[int]*seq) ([]error, error) {
	var errs []error
	for _, act := range acts {
		err := savepoint(ctx, tx, func() error { return a.run(ctx, tx, act, brandID, subID, tagSource, via, ref, seqs) })
		if err != nil {
			if transient(err) {
				return errs, err
			}
			errs = append(errs, fmt.Errorf("%s: %w", act.Type, err))
		}
	}
	return errs, nil
}

func (a *Actor) run(ctx context.Context, tx *sqlx.Tx, act actions.Action, brandID, subID int, tagSource, via, ref string,
	seqs map[int]*seq) error {
	// An action whose object is gone (or no longer the brand's) fails,
	// rather than doing nothing unnoticed.
	switch act.Type {
	case actions.AddTag, actions.RemoveTag:
		if err := ownObject(ctx, tx, "tags", act.TagID, brandID); err != nil {
			return err
		}
	case actions.AddToList, actions.RemoveFromList:
		if err := ownObject(ctx, tx, "lists", act.ListID, brandID); err != nil {
			return err
		}
	}

	switch act.Type {
	case actions.AddTag:
		ch, err := a.tags.AddTx(tx, brandID, []int{subID}, []int{act.TagID}, tagSource, ref)
		if err == nil && ch.Skipped > 0 {
			return ErrNotInBrand
		}
		return err

	case actions.RemoveTag:
		_, err := a.tags.RemoveTx(tx, brandID, []int{subID}, []int{act.TagID}, tagSource, ref)
		return err

	case actions.EnrollInSequence:
		var s *seq
		if seqs == nil {
			var err error
			if s, err = lockSeq(ctx, tx, brandID, act.SequenceID); err != nil {
				return err
			}
		} else {
			s = seqs[act.SequenceID]
			if s == nil || s.BrandID != brandID {
				return ErrNoSequence
			}
			if s.broken != nil {
				return fmt.Errorf("the sequence's conditions can't be used: %w", s.broken)
			}
		}
		got, err := enroll(ctx, tx, s, []candidate{{SubscriberID: subID, At: time.Now(), Mode: modeNormal, Ref: ref}}, via)
		if err == nil && len(got) == 0 {
			// Not on the list, not matching the entry conditions, or
			// enrolled before without re-entry.
			return ErrCannotEnroll
		}
		return err

	case actions.StopSequence:
		var ids []int64
		if err := tx.SelectContext(ctx, &ids, `SELECT e.id FROM sequence_enrollments e JOIN sequences s ON s.id = e.sequence_id
			WHERE e.sequence_id = $1 AND s.brand_id = $2 AND e.subscriber_id = $3 AND e.status IN ('active', 'paused')`,
			act.SequenceID, brandID, subID); err != nil {
			return err
		}
		return stop(ctx, tx, ids, "moved")

	case actions.AddToList:
		// A new subscription, never a resubscribe: an unsubscribed
		// subscriber stays unsubscribed. No opt-in e-mail is sent, so on a
		// double opt-in list it stays unconfirmed until confirmed.
		_, err := tx.ExecContext(ctx, `INSERT INTO subscriber_lists (subscriber_id, list_id, status)
			SELECT $1, l.id, 'unconfirmed' FROM lists l WHERE l.id = $2 AND l.brand_id = $3
			ON CONFLICT (subscriber_id, list_id) DO NOTHING`, subID, act.ListID, brandID)
		return err

	case actions.RemoveFromList:
		// As removing someone from a list in the admin: the subscription
		// is deleted.
		_, err := tx.ExecContext(ctx, `DELETE FROM subscriber_lists sl USING lists l
			WHERE l.id = sl.list_id AND sl.subscriber_id = $1 AND sl.list_id = $2 AND l.brand_id = $3`,
			subID, act.ListID, brandID)
		return err
	}
	return fmt.Errorf("unknown action %q", act.Type)
}

// ErrNotInBrand is returned by an action for a subscriber who no longer
// belongs to the brand.
var ErrNotInBrand = errors.New("the subscriber isn't in the brand")

// errGone is returned by an action whose object is gone.
type errGone string

func (e errGone) Error() string { return "no such " + string(e) }

// ownObject checks that tag or list id exists in the brand.
func ownObject(ctx context.Context, tx *sqlx.Tx, table string, id, brandID int) error {
	var ok bool
	q := `SELECT EXISTS (SELECT 1 FROM tags WHERE id = $1 AND brand_id = $2)`
	name := "tag"
	if table == "lists" {
		q, name = `SELECT EXISTS (SELECT 1 FROM lists WHERE id = $1 AND brand_id = $2)`, "list"
	}
	if err := tx.GetContext(ctx, &ok, q, id, brandID); err != nil {
		return err
	}
	if !ok {
		return errGone(name)
	}
	return nil
}

// EnrollSubscribers enrolls subscribers in sequence seqID of brand brandID
// now (by an action, an admin or the API): an active or paused sequence,
// subscribers who receive its list and match its entry conditions, as its
// re-entry setting allows. It returns the subscribers enrolled.
func EnrollSubscribers(ctx context.Context, db *sqlx.DB, brandID, seqID int, subs []int, via, ref string) ([]int, error) {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	s, err := lockSeq(ctx, tx, brandID, seqID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	cands := make([]candidate, len(subs))
	for i, id := range subs {
		cands[i] = candidate{SubscriberID: id, At: now, Mode: modeNormal, Ref: ref}
	}
	out, err := enroll(ctx, tx, s, cands, via)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}
