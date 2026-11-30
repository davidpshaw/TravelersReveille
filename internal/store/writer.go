package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrClosed is returned by Write after the store has been closed.
var ErrClosed = errors.New("store is closed")

// maxBatch is the most queued writes the writer folds into one transaction.
const maxBatch = 64

// writeReq is one queued change: a function to run inside a transaction and
// a channel to send its result back on.
type writeReq struct {
	fn   func(tx *sql.Tx) error
	done chan error
}

// Write queues fn to run on the single writer connection and waits for it to
// commit.
//
// fn gets a transaction and should only run SQL in it: no network calls or
// other slow work, because every other write waits while fn runs. If fn
// returns an error, only its own changes are rolled back; other writes in
// the same batch still commit.
//
// Parameters:
//   - ctx: stops waiting if cancelled. A change already started still finishes.
//   - fn: the change to make.
//
// Returns:
//   - error: fn's error, a commit error, ctx's error, or ErrClosed.
func (s *Store) Write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	req := writeReq{fn: fn, done: make(chan error, 1)}

	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return ErrClosed
	}
	select {
	case s.queue <- req:
	case <-ctx.Done():
		s.mu.RUnlock()
		return ctx.Err()
	}
	s.mu.RUnlock()

	select {
	case err := <-req.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// writerLoop is the writer goroutine. It takes queued writes, groups them
// into transactions, and reports each one's result. It returns when the
// queue is closed and empty.
//
// Parameters: none.
//
// Returns: nothing.
func (s *Store) writerLoop() {
	defer close(s.stopped)
	for req := range s.queue {
		batch := []writeReq{req}
	drain:
		for len(batch) < maxBatch {
			select {
			case next, ok := <-s.queue:
				if !ok {
					break drain
				}
				batch = append(batch, next)
			default:
				break drain
			}
		}
		s.runBatch(batch)
	}
}

// runBatch runs a group of writes in one transaction, each inside its own
// savepoint so one failure doesn't undo the others.
//
// Parameters:
//   - batch: the writes to run, in queue order.
//
// Returns: nothing; each write's result goes to its done channel.
func (s *Store) runBatch(batch []writeReq) {
	results := make([]error, len(batch))
	tx, err := s.w.Begin()
	if err != nil {
		for _, r := range batch {
			r.done <- fmt.Errorf("begin: %w", err)
		}
		return
	}

	for i, r := range batch {
		if _, err := tx.Exec("SAVEPOINT w"); err != nil {
			results[i] = err
			continue
		}
		results[i] = safeCall(r.fn, tx)
		if results[i] != nil {
			if _, err := tx.Exec("ROLLBACK TO w"); err != nil {
				s.log.Error("rollback to savepoint failed", "err", err)
			}
		}
		if _, err := tx.Exec("RELEASE w"); err != nil && results[i] == nil {
			results[i] = err
		}
	}

	if err := tx.Commit(); err != nil {
		for i := range results {
			if results[i] == nil {
				results[i] = fmt.Errorf("commit: %w", err)
			}
		}
	}
	for i, r := range batch {
		r.done <- results[i]
	}
}

// safeCall runs fn and turns a panic inside it into an error, so one bad
// write can't crash the writer goroutine and stall every other write.
//
// Parameters:
//   - fn: the write function to run.
//   - tx: the transaction to pass to it.
//
// Returns:
//   - err: fn's error, or an error describing the panic.
func safeCall(fn func(*sql.Tx) error, tx *sql.Tx) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("write panicked: %v", p)
		}
	}()
	return fn(tx)
}
