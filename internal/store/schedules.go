package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Schedule is a recurring wake for one device.
type Schedule struct {
	ID         int64     `json:"id"`
	DeviceID   int64     `json:"device_id"`
	DeviceName string    `json:"device_name"`
	Cron       string    `json:"cron"`
	Timezone   string    `json:"timezone"`
	Enabled    bool      `json:"enabled"`
	Verify     bool      `json:"verify"`
	LastRun    time.Time `json:"last_run"`
	LastResult string    `json:"last_result"`
	CreatedAt  time.Time `json:"created_at"`
}

// scheduleQuery selects every schedule column plus the device's nickname,
// MAC and last IP (used to show a name without loading all device names).
const scheduleQuery = `SELECT sc.id, sc.device_id, sc.cron_expr, sc.timezone, sc.enabled, sc.verify,
	coalesce(sc.last_run,0), sc.last_result, sc.created_at,
	d.nickname, coalesce(d.mac,''), d.last_ip
	FROM schedules sc JOIN devices d ON d.id = sc.device_id`

// scanSchedule reads one row produced by scheduleQuery.
//
// Parameters:
//   - row: the row scanner.
//   - names: every device's names, for working out the display name.
//
// Returns:
//   - Schedule: the schedule.
//   - error: non-nil if the row can't be read.
func scanSchedule(row interface{ Scan(...any) error }, names map[int64][]Name) (Schedule, error) {
	var sc Schedule
	var last, created int64
	var d Device
	err := row.Scan(&sc.ID, &sc.DeviceID, &sc.Cron, &sc.Timezone, &sc.Enabled, &sc.Verify,
		&last, &sc.LastResult, &created, &d.Nickname, &d.MAC, &d.IP)
	sc.LastRun, sc.CreatedAt = fromUnix(last), fromUnix(created)
	sc.DeviceName = displayName(d, names[sc.DeviceID])
	return sc, err
}

// ListSchedules returns schedules, optionally only those for one device.
//
// Parameters:
//   - ctx: cancels the query.
//   - deviceID: only this device's schedules, or 0 for all.
//
// Returns:
//   - []Schedule: the schedules, oldest first (never nil).
//   - error: non-nil if the query fails.
func (s *Store) ListSchedules(ctx context.Context, deviceID int64) ([]Schedule, error) {
	names, err := s.allNames(ctx)
	if err != nil {
		return nil, err
	}
	q, args := scheduleQuery, []any{}
	if deviceID != 0 {
		q += " WHERE sc.device_id = ?"
		args = append(args, deviceID)
	}
	q += " ORDER BY sc.id"
	return queryList(ctx, s.r, q, func(r *sql.Rows) (Schedule, error) { return scanSchedule(r, names) }, args...)
}

// GetSchedule returns one schedule.
//
// Parameters:
//   - ctx: cancels the query.
//   - id: the schedule ID.
//
// Returns:
//   - Schedule: the schedule.
//   - error: ErrNotFound if it doesn't exist, or a query error.
func (s *Store) GetSchedule(ctx context.Context, id int64) (Schedule, error) {
	names, err := s.allNames(ctx)
	if err != nil {
		return Schedule{}, err
	}
	sc, err := scanSchedule(s.r.QueryRowContext(ctx, scheduleQuery+" WHERE sc.id = ?", id), names)
	if errors.Is(err, sql.ErrNoRows) {
		return sc, ErrNotFound
	}
	return sc, err
}

// CreateSchedule adds a schedule. The caller must have checked the cron
// expression and time zone are valid.
//
// Parameters:
//   - ctx: cancels the write.
//   - sc: the schedule; ID, LastRun, LastResult and CreatedAt are ignored.
//
// Returns:
//   - int64: the new schedule's ID.
//   - error: ErrNotFound if the device doesn't exist, or a write error.
func (s *Store) CreateSchedule(ctx context.Context, sc Schedule) (int64, error) {
	var id int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM devices WHERE id = ?`, sc.DeviceID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		res, err := tx.Exec(`INSERT INTO schedules (device_id, cron_expr, timezone, enabled, verify, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, sc.DeviceID, sc.Cron, sc.Timezone, sc.Enabled, sc.Verify, unix(time.Now()))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// ScheduleUpdate holds the editable fields of a schedule. Nil fields are left alone.
type ScheduleUpdate struct {
	Cron     *string `json:"cron"`
	Timezone *string `json:"timezone"`
	Enabled  *bool   `json:"enabled"`
	Verify   *bool   `json:"verify"`
}

// UpdateSchedule changes a schedule. The caller must have validated any new
// cron expression or time zone.
//
// Parameters:
//   - ctx: cancels the write.
//   - id: the schedule ID.
//   - u: the fields to change.
//
// Returns:
//   - error: ErrNotFound if it doesn't exist, or a write error.
func (s *Store) UpdateSchedule(ctx context.Context, id int64, u ScheduleUpdate) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE schedules SET
				cron_expr = coalesce(?, cron_expr), timezone = coalesce(?, timezone),
				enabled = coalesce(?, enabled), verify = coalesce(?, verify)
			WHERE id = ?`, u.Cron, u.Timezone, u.Enabled, u.Verify, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DeleteSchedule removes a schedule.
//
// Parameters:
//   - ctx: cancels the write.
//   - id: the schedule ID.
//
// Returns:
//   - error: ErrNotFound if it doesn't exist, or a write error.
func (s *Store) DeleteSchedule(ctx context.Context, id int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM schedules WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// RecordScheduleRun saves when a schedule last ran and what happened.
//
// Parameters:
//   - ctx: cancels the write.
//   - id: the schedule ID.
//   - at: when it ran.
//   - result: a short description, e.g. "sent" or "skipped: late".
//
// Returns:
//   - error: non-nil if the write fails.
func (s *Store) RecordScheduleRun(ctx context.Context, id int64, at time.Time, result string) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE schedules SET last_run = ?, last_result = ? WHERE id = ?`, unix(at), result, id)
		return err
	})
}
