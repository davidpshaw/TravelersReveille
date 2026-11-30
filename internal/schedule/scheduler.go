package schedule

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/events"
	"github.com/davidpshaw/TravelersReveille/internal/store"
	"github.com/davidpshaw/TravelersReveille/internal/wol"
)

// lateLimit is how late a run may start and still go ahead. A run delayed
// longer (the container was down, or the host was asleep) is skipped,
// because a wake hours late is usually unwanted.
const lateLimit = 2 * time.Minute

// Validate checks a cron expression and time zone before they are saved.
//
// Parameters:
//   - expr: the cron expression.
//   - tz: an IANA time zone name, e.g. "America/New_York".
//
// Returns:
//   - error: non-nil, with a readable reason, if either is invalid or the
//     expression never fires.
func Validate(expr, tz string) error {
	c, err := Parse(expr)
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("unknown time zone %q", tz)
	}
	if c.Next(time.Now().In(loc)).IsZero() {
		return fmt.Errorf("%q never runs", expr)
	}
	return nil
}

// NextRun works out when a schedule will next fire.
//
// Parameters:
//   - expr: the cron expression.
//   - tz: the time zone name.
//   - after: the starting point.
//
// Returns:
//   - time.Time: the next run, or the zero time if the schedule is invalid.
func NextRun(expr, tz string, after time.Time) time.Time {
	c, err := Parse(expr)
	if err != nil {
		return time.Time{}
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}
	}
	return c.Next(after.In(loc))
}

// Scheduler fires wakes when schedules come due.
type Scheduler struct {
	store  *store.Store
	waker  *wol.Waker
	hub    *events.Hub
	log    *slog.Logger
	reload chan struct{}
}

// NewScheduler creates a scheduler. Call Run to start it.
//
// Parameters:
//   - st: where schedules are stored.
//   - waker: sends the wake packets.
//   - hub: where to publish schedule results.
//   - log: where to log.
//
// Returns:
//   - *Scheduler: ready to Run.
func NewScheduler(st *store.Store, waker *wol.Waker, hub *events.Hub, log *slog.Logger) *Scheduler {
	return &Scheduler{store: st, waker: waker, hub: hub, log: log, reload: make(chan struct{}, 1)}
}

// Reload tells the scheduler that schedules changed, so it re-reads them.
//
// Parameters: none.
//
// Returns: nothing.
func (s *Scheduler) Reload() {
	select {
	case s.reload <- struct{}{}:
	default:
	}
}

// pending is one schedule and when it next fires.
type pending struct {
	sc  store.Schedule
	due time.Time
}

// Run loads the schedules, sleeps until the next one is due, fires it, and
// repeats until ctx is cancelled. Schedules are kept only in the database,
// so they survive restarts. A run missed while the app was stopped is not
// made up later.
//
// Parameters:
//   - ctx: stops the scheduler when cancelled.
//
// Returns: nothing.
func (s *Scheduler) Run(ctx context.Context) {
	for {
		upcoming, err := s.load(ctx, time.Now())
		if err != nil {
			s.log.Error("loading schedules failed; retrying in a minute", "err", err)
		}
		wait := time.Hour
		if err != nil {
			wait = time.Minute
		} else if len(upcoming) > 0 {
			wait = time.Until(upcoming[0].due)
		}

		timer := time.NewTimer(max(wait, 0))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.reload:
			timer.Stop()
		case <-timer.C:
			s.fireDue(ctx, upcoming)
		}
	}
}

// load reads the enabled schedules and works out each one's next run,
// soonest first.
//
// Parameters:
//   - ctx: cancels the query.
//   - now: the time to look ahead from.
//
// Returns:
//   - []pending: enabled schedules with their next run, soonest first.
//   - error: non-nil if the schedules can't be read.
func (s *Scheduler) load(ctx context.Context, now time.Time) ([]pending, error) {
	all, err := s.store.ListSchedules(ctx, 0)
	if err != nil {
		return nil, err
	}
	var out []pending
	for _, sc := range all {
		if !sc.Enabled {
			continue
		}
		from := now
		if sc.LastRun.After(from) {
			from = sc.LastRun
		}
		due := NextRun(sc.Cron, sc.Timezone, from)
		// On the night clocks go back, 1:30 happens twice; run only once.
		if !due.IsZero() && !sc.LastRun.IsZero() && sameWallMinute(due, sc.LastRun) {
			due = NextRun(sc.Cron, sc.Timezone, due)
		}
		if !due.IsZero() {
			out = append(out, pending{sc: sc, due: due})
		}
	}
	for i := 1; i < len(out); i++ { // small list: insertion sort keeps it simple
		for j := i; j > 0 && out[j].due.Before(out[j-1].due); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// sameWallMinute reports whether two times show the same date and clock
// minute in a's time zone.
//
// Parameters:
//   - a: the first time (its zone is used for both).
//   - b: the second time.
//
// Returns:
//   - bool: true if the wall-clock minute is the same.
func sameWallMinute(a, b time.Time) bool {
	return a.Format("2006-01-02 15:04") == b.In(a.Location()).Format("2006-01-02 15:04")
}

// fireDue runs every schedule whose time has come, or records it as
// skipped if it is too late.
//
// Parameters:
//   - ctx: cancels the wakes.
//   - upcoming: the schedules computed by load.
//
// Returns: nothing.
func (s *Scheduler) fireDue(ctx context.Context, upcoming []pending) {
	now := time.Now()
	for _, p := range upcoming {
		if p.due.After(now) {
			break
		}
		result := "sent"
		if late := now.Sub(p.due); late > lateLimit {
			result = fmt.Sprintf("skipped: %s late", late.Round(time.Second))
		} else {
			entry, err := s.waker.Wake(ctx, wol.Request{DeviceID: p.sc.DeviceID, Trigger: "schedule", Verify: p.sc.Verify})
			switch {
			case err != nil:
				result = "error: " + err.Error()
			case entry.Result == "waiting":
				result = "sent, checking"
			}
		}
		s.log.Info("schedule ran", "schedule", p.sc.ID, "device", p.sc.DeviceID, "result", result)
		if err := s.store.RecordScheduleRun(ctx, p.sc.ID, p.due, result); err != nil {
			s.log.Error("recording schedule run failed", "err", err)
		}
		s.hub.Publish("schedules", map[string]any{"id": p.sc.ID, "result": result})
	}
}
