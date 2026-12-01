package automation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
)

// Enrollment changes made by the owner (the admin and the API). Each locks
// its sequence before its enrollments (the order every sequence change
// takes) and works only in the given brand: another brand's sequence or
// enrollment is ErrNoSequence / ErrNoEnrollment, exactly like a missing one.

// ErrNoEnrollment is returned for an enrollment that doesn't exist in the
// sequence (or can't be changed that way).
var ErrNoEnrollment = errors.New("no such enrollment")

// ErrCannotEnroll is returned when restarting an enrollment whose
// subscriber can't be enrolled now (no longer receiving the list,
// blocklisted, or not matching the entry conditions); the enrollment is
// left as it was.
var ErrCannotEnroll = errors.New("the subscriber can't be enrolled now")

// ErrStepSent is returned when moving an enrollment to a step it was
// already sent (the sender never sends a step twice).
var ErrStepSent = errors.New("the step was already sent to the subscriber")

// ErrNoStep is returned when moving to a step that isn't the sequence's,
// or is archived.
var ErrNoStep = errors.New("no such step")

// existingChunk is how many subscribers EnrollExisting enrolls per
// statement.
const existingChunk = 5000

// lockSeq key-share-locks a sequence of the brand (active or paused) and
// returns it.
func lockSeq(ctx context.Context, tx *sqlx.Tx, brandID, seqID int) (*seq, error) {
	var ok bool
	if err := tx.GetContext(ctx, &ok, `SELECT TRUE FROM sequences WHERE id = $1 AND brand_id = $2 FOR KEY SHARE`, seqID, brandID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoSequence
		}
		return nil, err
	}
	seqs, err := loadSeqs(ctx, tx, "active", "paused")
	if err != nil {
		return nil, err
	}
	s, found := seqs[seqID]
	if !found || s.BrandID != brandID {
		return nil, ErrNoSequence
	}
	if s.broken != nil {
		return nil, fmt.Errorf("the sequence's conditions can't be used: %w", s.broken)
	}
	return s, nil
}

// EnrollExisting enrolls the subscribers who receive sequence seqID's list
// now (as its entry conditions and re-entry allow), their first e-mails
// spread evenly over stagger from now (each still moved into the send
// window), oldest subscription first. It works in chunks, each its own
// short transaction, so a large list never holds the sequence for long;
// running it again only enrolls those not enrolled yet. It returns how many
// were enrolled.
func EnrollExisting(ctx context.Context, db *sqlx.DB, brandID, seqID int, stagger time.Duration, via, ref string) (int, error) {
	var listID int
	if err := db.GetContext(ctx, &listID, `SELECT list_id FROM sequences WHERE id = $1 AND brand_id = $2 AND status IN ('active', 'paused')`,
		seqID, brandID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNoSequence
		}
		return 0, err
	}
	var subs []int
	if err := db.SelectContext(ctx, &subs, `SELECT sl.subscriber_id FROM subscriber_lists sl
		JOIN lists l ON l.id = sl.list_id
		JOIN subscribers sub ON sub.id = sl.subscriber_id AND sub.status != 'blocklisted'
		WHERE sl.list_id = $1 AND `+receives+`
		ORDER BY sl.created_at, sl.subscriber_id`, listID); err != nil {
		return 0, err
	}

	now := time.Now()
	step := time.Duration(0)
	if len(subs) > 1 && stagger > 0 {
		step = stagger / time.Duration(len(subs)-1)
	}
	n := 0
	for i := 0; i < len(subs); i += existingChunk {
		end := min(i+existingChunk, len(subs))
		cands := make([]candidate, 0, end-i)
		for j, id := range subs[i:end] {
			cands = append(cands, candidate{SubscriberID: id, At: now.Add(time.Duration(i+j) * step), Mode: modeNormal, Ref: ref})
		}
		got, err := enrollChunk(ctx, db, brandID, seqID, cands, via)
		n += got
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// enrollChunk enrolls candidates in one transaction (the sequence locked
// first, re-read so its current settings apply).
func enrollChunk(ctx context.Context, db *sqlx.DB, brandID, seqID int, cands []candidate, via string) (int, error) {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	s, err := lockSeq(ctx, tx, brandID, seqID)
	if err != nil {
		return 0, err
	}
	got, err := enroll(ctx, tx, s, cands, via)
	if err != nil {
		return 0, err
	}
	return len(got), tx.Commit()
}

// lockEnrollment locks an enrollment of a sequence (after the sequence).
func lockEnrollment(ctx context.Context, tx *sqlx.Tx, seqID int, id int64) (enrollment, error) {
	var e enrollment
	if err := tx.GetContext(ctx, &e, `SELECT id, subscriber_id, status::TEXT AS status, last_position_sent
		FROM sequence_enrollments WHERE id = $1 AND sequence_id = $2 FOR UPDATE`, id, seqID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return e, ErrNoEnrollment
		}
		return e, err
	}
	return e, nil
}

type enrollment struct {
	ID           int64  `db:"id"`
	SubscriberID int    `db:"subscriber_id"`
	Status       string `db:"status"`
	LastPos      int    `db:"last_position_sent"`
}

// StopEnrollment stops a current enrollment (reason manual).
func StopEnrollment(ctx context.Context, db *sqlx.DB, brandID, seqID int, id int64) error {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := lockSeq(ctx, tx, brandID, seqID); err != nil {
		return err
	}
	e, err := lockEnrollment(ctx, tx, seqID, id)
	if err != nil {
		return err
	}
	if e.Status != "active" && e.Status != "paused" {
		return ErrNoEnrollment
	}
	if err := stop(ctx, tx, []int64{id}, "manual"); err != nil {
		return err
	}
	return tx.Commit()
}

// RestartEnrollment starts an enrollment's subscriber on the sequence
// again from the first step: the enrollment is stopped if current, and a
// new one begins (if the subscriber still receives the list and matches
// the entry conditions). It reports whether the subscriber was enrolled.
func RestartEnrollment(ctx context.Context, db *sqlx.DB, brandID, seqID int, id int64, via, ref string) (bool, error) {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	s, err := lockSeq(ctx, tx, brandID, seqID)
	if err != nil {
		return false, err
	}
	e, err := lockEnrollment(ctx, tx, seqID, id)
	if err != nil {
		return false, err
	}
	if e.Status == "active" || e.Status == "paused" {
		if err := stop(ctx, tx, []int64{id}, "manual"); err != nil {
			return false, err
		}
	}
	got, err := enroll(ctx, tx, s, []candidate{{SubscriberID: e.SubscriberID, At: time.Now(), Mode: modeRestart, Ref: ref}}, via)
	if err != nil {
		return false, err
	}
	if len(got) == 0 {
		return false, ErrCannotEnroll // Rolled back: the enrollment stays.
	}
	return true, tx.Commit()
}

// MoveEnrollment moves a current enrollment to a step: that step is the
// next one sent, now (in the send window).
func MoveEnrollment(ctx context.Context, db *sqlx.DB, brandID, seqID int, id int64, stepID int) error {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	s, err := lockSeq(ctx, tx, brandID, seqID)
	if err != nil {
		return err
	}
	e, err := lockEnrollment(ctx, tx, seqID, id)
	if err != nil {
		return err
	}
	if e.Status != "active" && e.Status != "paused" {
		return ErrNoEnrollment
	}
	var st struct {
		Position int  `db:"position"`
		Sent     bool `db:"sent"`
	}
	if err := tx.GetContext(ctx, &st, `SELECT position, EXISTS (SELECT 1 FROM sequence_sends WHERE enrollment_id = $3 AND step_id = $1) AS sent
		FROM sequence_steps WHERE id = $1 AND sequence_id = $2 AND status != 'archived'`, stepID, seqID, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoStep
		}
		return err
	}
	if st.Sent {
		return ErrStepSent
	}
	pos := st.Position
	if _, err := tx.ExecContext(ctx, `UPDATE sequence_enrollments SET last_position_sent = $2, next_send_at = $3, updated_at = NOW()
		WHERE id = $1`, id, pos-1, s.win.Next(time.Now())); err != nil {
		return err
	}
	return tx.Commit()
}

// EnrollmentRow is an enrollment as listed in the admin and the API.
type EnrollmentRow struct {
	ID            int64      `db:"id" json:"id"`
	SubscriberID  int        `db:"subscriber_id" json:"subscriber_id"`
	Email         string     `db:"email" json:"email"`
	Name          string     `db:"name" json:"name"`
	Status        string     `db:"status" json:"status"`
	StoppedReason *string    `db:"stopped_reason" json:"stopped_reason"`
	EnrolledVia   string     `db:"enrolled_via" json:"enrolled_via"`
	LastPosition  int        `db:"last_position_sent" json:"last_position_sent"`
	NextSendAt    *time.Time `db:"next_send_at" json:"next_send_at"`
	EnrolledAt    time.Time  `db:"enrolled_at" json:"enrolled_at"`
	CompletedAt   *time.Time `db:"completed_at" json:"completed_at"`
	ConvertedAt   *time.Time `db:"converted_at" json:"converted_at"`
}

// ListEnrollments returns a sequence's enrollments, newest first, with a
// status ("" for any), subscriber (0 for any) and last step sent (its
// position; 0 for none sent yet, -1 for any), and the total.
func ListEnrollments(ctx context.Context, db *sqlx.DB, seqID int, status string, subID, pos, offset, limit int) ([]EnrollmentRow, int, error) {
	const where = `WHERE e.sequence_id = $1 AND ($2 = '' OR e.status::TEXT = $2) AND ($3 = 0 OR e.subscriber_id = $3)
		AND ($4 < 0 OR e.last_position_sent = $4)`
	out := []EnrollmentRow{}
	if err := db.SelectContext(ctx, &out, `SELECT e.id, e.subscriber_id, s.email, s.name, e.status::TEXT AS status,
		e.stopped_reason::TEXT AS stopped_reason, e.enrolled_via::TEXT AS enrolled_via, e.last_position_sent,
		e.next_send_at, e.enrolled_at, e.completed_at, e.converted_at
		FROM sequence_enrollments e JOIN subscribers s ON s.id = e.subscriber_id `+where+`
		ORDER BY e.id DESC OFFSET $5 LIMIT $6`, seqID, status, subID, pos, offset, limit); err != nil {
		return nil, 0, err
	}
	var total int
	if err := db.GetContext(ctx, &total, `SELECT COUNT(*) FROM sequence_enrollments e `+where, seqID, status, subID, pos); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}
