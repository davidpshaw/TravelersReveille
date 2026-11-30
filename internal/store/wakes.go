package store

import (
	"context"
	"database/sql"
	"time"
)

// WakeEntry is one row of wake history.
type WakeEntry struct {
	ID           int64     `json:"id"`
	DeviceID     int64     `json:"device_id"`
	MAC          string    `json:"mac"`
	Trigger      string    `json:"trigger"`
	SentAt       time.Time `json:"sent_at"`
	CameOnlineAt time.Time `json:"came_online_at"`
	Result       string    `json:"result"`
}

// LogWake records that a wake packet was sent.
//
// Parameters:
//   - ctx: cancels the write.
//   - deviceID: the device, or 0 for a wake by raw MAC address.
//   - mac: the MAC address the packet targeted.
//   - trigger: "manual", "schedule" or "api".
//   - result: the starting result, e.g. "sent" or "waiting".
//
// Returns:
//   - int64: the new log entry's ID, for updating it later.
//   - error: non-nil if the write fails.
func (s *Store) LogWake(ctx context.Context, deviceID int64, mac, trigger, result string) (int64, error) {
	var id int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		var dev any
		if deviceID != 0 {
			dev = deviceID
		}
		res, err := tx.Exec(`INSERT INTO wake_log (device_id, mac, trigger, sent_at, result) VALUES (?, ?, ?, ?, ?)`,
			dev, mac, trigger, unix(time.Now()), result)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// FinishWake records how a wake ended.
//
// Parameters:
//   - ctx: cancels the write.
//   - id: the log entry ID from LogWake.
//   - onlineAt: when the device answered, or the zero time if it didn't.
//   - result: e.g. "online" or "no response".
//
// Returns:
//   - error: non-nil if the write fails.
func (s *Store) FinishWake(ctx context.Context, id int64, onlineAt time.Time, result string) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		var at any
		if !onlineAt.IsZero() {
			at = unix(onlineAt)
		}
		_, err := tx.Exec(`UPDATE wake_log SET came_online_at = ?, result = ? WHERE id = ?`, at, result, id)
		return err
	})
}

// ListWakes returns recent wake history, newest first.
//
// Parameters:
//   - ctx: cancels the query.
//   - deviceID: only this device's wakes, or 0 for all.
//   - limit: the most entries to return.
//
// Returns:
//   - []WakeEntry: the entries (never nil).
//   - error: non-nil if the query fails.
func (s *Store) ListWakes(ctx context.Context, deviceID int64, limit int) ([]WakeEntry, error) {
	q := `SELECT id, coalesce(device_id,0), mac, trigger, sent_at, coalesce(came_online_at,0), result FROM wake_log`
	args := []any{}
	if deviceID != 0 {
		q += ` WHERE device_id = ?`
		args = append(args, deviceID)
	}
	q += ` ORDER BY sent_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	return queryList(ctx, s.r, q, func(r *sql.Rows) (WakeEntry, error) {
		var w WakeEntry
		var sent, online int64
		err := r.Scan(&w.ID, &w.DeviceID, &w.MAC, &w.Trigger, &sent, &online, &w.Result)
		w.SentAt, w.CameOnlineAt = fromUnix(sent), fromUnix(online)
		return w, err
	}, args...)
}
