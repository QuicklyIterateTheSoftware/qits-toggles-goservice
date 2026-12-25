// Package store keeps the declared toggles, their rules, the frozen answers and the usage.
//
// Every call waits while Postgres is away, for up to half a minute, and repeats work that a lost connection
// cut off. Each write is one statement or one transaction, so a repeat is all or nothing.
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"qits.wohlben.eu/qits-integrations-golib/db"
	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
	"qits.wohlben.eu/qits-toggles-goservice/internal/declared"
	"qits.wohlben.eu/qits-toggles-goservice/internal/rules"
)

var (
	// ErrUnknown says that no toggle is declared with that slug.
	ErrUnknown = errors.New("no such toggle")
	// ErrStale says that the rules changed since the named version was read.
	ErrStale = errors.New("the rules changed since")
)

// Stored is a toggle with its rules in order and its usage.
type Stored struct {
	Slug            string
	Type            string
	Description     string
	DeclaredDefault bool
	FirstDeclaredAt time.Time
	Version         int64
	Rules           []rules.Rule
	LastUsedAt      *time.Time // the last retirement run that saw a deployed pact read it
	RemovalTicket   *string
}

// Store reads and writes the toggles.
type Store struct {
	// Now is the clock of the announcements, the same one the evaluation has.
	Now func() time.Time
	// OnChange is called after every try to replace rules, also a failed one: a commit whose answer
	// was lost may stand all the same. Nil for none.
	OnChange func()

	pool *db.Pool
	q    *Queries
}

// Open returns the store on pool.
func Open(pool *db.Pool) *Store { return &Store{Now: time.Now, pool: pool, q: New(pool)} }

// retry repeats fn while the database is away. db.Retry does not know two signs of that: 57P01, a
// server that shuts down, and a connection that ends in the middle of an answer.
func retry(ctx context.Context, fn func(context.Context) error) error {
	return db.Retry(ctx, func(ctx context.Context) error {
		err := fn(ctx)
		if hasCode(err, "57P01") || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("%w: %v", net.ErrClosed, err)
		}
		return err
	})
}

func hasCode(err error, code string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == code
}

const commitTimeout = 10 * time.Second

// inTx runs fn in one transaction, and again when the connection is lost.
func (s *Store) inTx(ctx context.Context, fn func(*Queries) error) error {
	return retry(ctx, func(ctx context.Context) error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := fn(s.q.WithTx(tx)); err != nil {
			return err
		}
		// A caller that hangs up now must not leave it open whether the transaction stands.
		commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
		defer cancel()
		return tx.Commit(commit)
	})
}

// Reconciled names what a reconcile did, each list sorted.
type Reconciled struct{ Created, Kept, Deleted []string }

// Reconcile brings the store in line with the declarations: a new slug starts with one STATIC rule
// holding its default, a known one keeps its rules, and one no longer declared is deleted. Replicas
// that start at once do it one after the other. Each slug created or deleted is announced.
func (s *Store) Reconcile(ctx context.Context, toggles []declared.Toggle) (Reconciled, error) {
	if err := declared.Check(toggles); err != nil {
		return Reconciled{}, err
	}
	var done Reconciled
	err := s.inTx(ctx, func(q *Queries) error {
		done = Reconciled{}
		if err := q.LockReconcile(ctx); err != nil {
			return err
		}
		held, err := q.ListSlugs(ctx)
		if err != nil {
			return err
		}
		for _, t := range toggles {
			if slices.Contains(held, t.Slug) {
				done.Kept = append(done.Kept, t.Slug)
				if err := q.UpdateDeclaration(ctx, UpdateDeclarationParams{Slug: t.Slug, Description: t.Description, DeclaredDefault: t.Default}); err != nil {
					return err
				}
				continue
			}
			done.Created = append(done.Created, t.Slug)
			if err := q.InsertToggle(ctx, InsertToggleParams{Slug: t.Slug, Description: t.Description, DeclaredDefault: t.Default}); err != nil {
				return err
			}
			if err := insertRules(ctx, q, t.Slug, []rules.Rule{rules.Always(t.Default)}); err != nil {
				return err
			}
			if err := s.announce(ctx, q, t.Slug, new(int64(0)), Created); err != nil {
				return err
			}
		}
		for _, slug := range held {
			if slices.Contains(done.Kept, slug) {
				continue
			}
			done.Deleted = append(done.Deleted, slug)
			if err := q.DeleteToggle(ctx, slug); err != nil {
				return err
			}
			if err := s.announce(ctx, q, slug, nil, Deleted); err != nil {
				return err
			}
		}
		slices.Sort(done.Created)
		slices.Sort(done.Kept)
		return nil
	})
	return done, err
}

func insertRules(ctx context.Context, q *Queries, slug string, list []rules.Rule) error {
	for i, r := range list {
		err := q.InsertRule(ctx, InsertRuleParams{
			Slug: slug, Position: int32(i), Kind: r.Kind.String(), Value: r.Value,
			UserSubjects: r.UserSubjects, AfterInstant: r.AfterInstant,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// List is every toggle, by slug.
func (s *Store) List(ctx context.Context) ([]Stored, error) { return s.read(ctx, nil) }

// Find is one toggle, or ErrUnknown.
func (s *Store) Find(ctx context.Context, slug string) (Stored, error) {
	found, err := s.read(ctx, &slug)
	if err != nil {
		return Stored{}, err
	}
	if len(found) == 0 {
		return Stored{}, ErrUnknown
	}
	return found[0], nil
}

func (s *Store) read(ctx context.Context, slug *string) ([]Stored, error) {
	var rows []ListTogglesRow
	err := retry(ctx, func(ctx context.Context) (err error) {
		rows, err = s.q.ListToggles(ctx, slug)
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []Stored
	for _, r := range rows {
		if len(out) == 0 || out[len(out)-1].Slug != r.Slug {
			out = append(out, Stored{
				Slug: r.Slug, Type: r.Type, Description: r.Description, DeclaredDefault: r.DeclaredDefault,
				FirstDeclaredAt: r.FirstDeclaredAt, Version: r.Version,
				LastUsedAt: r.LastUsedAt, RemovalTicket: r.RemovalTicket,
			})
		}
		kind, err := apigen.ParseRuleKind(r.Kind)
		if err != nil {
			return nil, err
		}
		t := &out[len(out)-1]
		t.Rules = append(t.Rules, rules.Rule{
			Kind: kind, Value: r.Value, UserSubjects: r.UserSubjects, AfterInstant: r.AfterInstant,
		})
	}
	return out, nil
}

// ReplaceRules replaces a toggle's checked rules when version is the one held, and moves the
// version by one, and announces it. Else it changes nothing and answers ErrStale or ErrUnknown.
func (s *Store) ReplaceRules(ctx context.Context, slug string, version int64, list []rules.Rule) error {
	if s.OnChange != nil {
		defer s.OnChange()
	}
	return s.inTx(ctx, func(q *Queries) error {
		// First what came with the old rules. This also moves the time mark to now, so that an instant
		// in the past is not announced as TIME: the announcement of the rules covers it.
		if _, _, err := s.announceMoments(ctx, q); err != nil {
			return err
		}
		moved, err := q.MoveVersion(ctx, MoveVersionParams{Slug: slug, Version: version})
		if err != nil {
			return err
		}
		if moved == 0 {
			known, err := q.ToggleExists(ctx, slug)
			switch {
			case err != nil:
				return err
			case known:
				return ErrStale
			}
			return ErrUnknown
		}
		if err := q.DeleteRules(ctx, slug); err != nil {
			return err
		}
		if err := insertRules(ctx, q, slug, list); err != nil {
			return err
		}
		return s.announce(ctx, q, slug, new(version+1), Rules)
	})
}

// Evaluate is the toggle's answer for the call chain origin: the one the chain already got, else
// decide's, kept for the rest of the chain. Calls that race on one chain all answer the first one
// written. It takes one statement for a chain with an answer and two for a new one.
func (s *Store) Evaluate(ctx context.Context, slug, origin string, decide func([]rules.Rule) (bool, error)) (bool, error) {
	var answer bool
	err := retry(ctx, func(ctx context.Context) error {
		rows, err := s.q.ReadForEvaluation(ctx, ReadForEvaluationParams{Slug: slug, OriginTraceID: origin})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return ErrUnknown
		}
		if rows[0].Frozen != nil {
			answer = *rows[0].Frozen
			return nil
		}
		list := make([]rules.Rule, len(rows))
		for i, r := range rows {
			kind, err := apigen.ParseRuleKind(r.Kind)
			if err != nil {
				return err
			}
			list[i] = rules.Rule{Kind: kind, Value: r.Value, UserSubjects: r.UserSubjects, AfterInstant: r.AfterInstant}
		}
		value, err := decide(list)
		if err != nil {
			return err
		}
		answer, err = s.q.Freeze(ctx, FreezeParams{Slug: slug, OriginTraceID: origin, Value: value})
		if hasCode(err, "23503") { // foreign key: a reconcile deleted the toggle in between
			return ErrUnknown
		}
		return err
	})
	return answer, err
}

// PurgeFreezes deletes the answers frozen before then, and says how many.
func (s *Store) PurgeFreezes(ctx context.Context, then time.Time) (int64, error) {
	var gone int64
	err := retry(ctx, func(ctx context.Context) (err error) {
		gone, err = s.q.PurgeFreezes(ctx, then)
		return err
	})
	return gone, err
}

// MarkUsed records that a deployed pact reads each of slugs. An undeclared slug is skipped.
func (s *Store) MarkUsed(ctx context.Context, slugs []string, at time.Time) error {
	return retry(ctx, func(ctx context.Context) error {
		return s.q.MarkUsed(ctx, MarkUsedParams{At: at, Slugs: slugs})
	})
}

// SetRemovalTicket holds ticket as the toggle's removal ticket; nil for none.
func (s *Store) SetRemovalTicket(ctx context.Context, slug string, ticket *string) error {
	return retry(ctx, func(ctx context.Context) error {
		return s.q.SetRemovalTicket(ctx, SetRemovalTicketParams{Slug: slug, Ticket: ticket})
	})
}
