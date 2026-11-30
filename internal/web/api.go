package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/schedule"
	"github.com/davidpshaw/TravelersReveille/internal/store"
	"github.com/davidpshaw/TravelersReveille/internal/wol"
)

// maxBody limits request bodies; every API request is small JSON.
const maxBody = 64 << 10

// writeJSON sends v as a JSON response.
//
// Parameters:
//   - w: the response writer.
//   - status: the HTTP status code.
//   - v: the value to encode.
//
// Returns: nothing.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError sends {"error": msg} with the given status.
//
// Parameters:
//   - w: the response writer.
//   - status: the HTTP status code.
//   - msg: a message a person can read.
//
// Returns: nothing.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// storeError turns a store error into the right HTTP response: 404 for
// "not found", 500 (with the detail logged, not shown) for anything else.
//
// Parameters:
//   - w: the response writer.
//   - err: the error.
//
// Returns: nothing.
func (s *Server) storeError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.Log.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error; see the container log")
}

// readJSON decodes a JSON request body, rejecting unknown fields so typos
// in API calls are reported instead of silently ignored.
//
// Parameters:
//   - w: the response writer (used to cap the body size).
//   - r: the request.
//   - v: where to decode into.
//
// Returns:
//   - error: non-nil if the body is missing, too big, or not valid JSON for v.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

// pathID reads the numeric {id} from the URL.
//
// Parameters:
//   - r: the request.
//
// Returns:
//   - int64: the ID.
//   - bool: false if the ID is missing or not a positive number.
func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// health reports whether the database and writer are working. Docker's
// HEALTHCHECK calls it.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Store.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
}

// listDevices answers GET /api/devices?online=true|false&q=text&subnet=cidr.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.DeviceFilter{Query: strings.TrimSpace(q.Get("q")), Subnet: q.Get("subnet")}
	if v := q.Get("online"); v != "" {
		b := v == "true" || v == "1"
		f.Online = &b
	}
	devs, err := s.Store.ListDevices(r.Context(), f)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, devs)
}

// getDevice answers GET /api/devices/{id} with the full device record and
// its schedules.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad device id")
		return
	}
	d, err := s.Store.GetDevice(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	scheds, err := s.Store.ListSchedules(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"device": d, "schedules": withNextRun(scheds)})
}

// updateDevice answers PATCH /api/devices/{id}. The body may contain
// nickname, notes, wol_broadcast, wol_port and secureon; omitted fields are
// left as they are.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) updateDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad device id")
		return
	}
	var u store.DeviceUpdate
	if err := readJSON(w, r, &u); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateDeviceUpdate(u); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.Store.UpdateDevice(r.Context(), id, u); err != nil {
		s.storeError(w, err)
		return
	}
	s.Hub.Publish("devices", map[string]any{"changed": []int64{id}})
	s.getDevice(w, r)
}

// validateDeviceUpdate checks the editable device fields.
//
// Parameters:
//   - u: the requested changes.
//
// Returns:
//   - error: non-nil, with a readable reason, if a field is invalid.
func validateDeviceUpdate(u store.DeviceUpdate) error {
	if u.Nickname != nil && len(*u.Nickname) > 100 {
		return errors.New("nickname must be 100 characters or fewer")
	}
	if u.Notes != nil && len(*u.Notes) > 2000 {
		return errors.New("notes must be 2000 characters or fewer")
	}
	if u.WOLPort != nil && (*u.WOLPort < 1 || *u.WOLPort > 65535) {
		return errors.New("wake port must be 1-65535")
	}
	if u.WOLBroadcast != nil && strings.TrimSpace(*u.WOLBroadcast) != "" && net.ParseIP(strings.TrimSpace(*u.WOLBroadcast)).To4() == nil {
		return errors.New("broadcast address must be an IPv4 address, or empty for the subnet default")
	}
	if u.SecureOn != nil && strings.TrimSpace(*u.SecureOn) != "" {
		if _, err := wol.ParseMAC(*u.SecureOn); err != nil {
			return errors.New("SecureOn password must be 6 bytes written like a MAC address")
		}
	}
	return nil
}

// deleteDevice answers DELETE /api/devices/{id}.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad device id")
		return
	}
	if err := s.Store.DeleteDevice(r.Context(), id); err != nil {
		s.storeError(w, err)
		return
	}
	s.Scheduler.Reload() // the device's schedules were deleted with it
	s.Hub.Publish("devices", map[string]any{"deleted": []int64{id}})
	w.WriteHeader(http.StatusNoContent)
}

// wakeDevice answers POST /api/devices/{id}/wake?verify=true|false.
// Verification is on unless verify=false.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) wakeDevice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad device id")
		return
	}
	trigger := "manual"
	if r.Header.Get("Authorization") != "" {
		trigger = "api"
	}
	entry, err := s.Waker.Wake(r.Context(), wol.Request{DeviceID: id, Trigger: trigger, Verify: r.URL.Query().Get("verify") != "false"})
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, entry)
}

// wakeMAC answers POST /api/wake with body {"mac": "...", "verify": bool},
// for devices that have never been discovered.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) wakeMAC(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MAC    string `json:"mac"`
		Verify bool   `json:"verify"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	trigger := "manual"
	if r.Header.Get("Authorization") != "" {
		trigger = "api"
	}
	entry, err := s.Waker.Wake(r.Context(), wol.Request{MAC: body.MAC, Trigger: trigger, Verify: body.Verify})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, entry)
}

// deviceWakes answers GET /api/devices/{id}/wakes with the last 50 wakes.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) deviceWakes(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad device id")
		return
	}
	list, err := s.Store.ListWakes(r.Context(), id, 50)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// allWakes answers GET /api/wakes with the last 100 wakes for all devices.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) allWakes(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListWakes(r.Context(), 0, 100)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// scheduleView is a schedule plus its next run time, for the API.
type scheduleView struct {
	store.Schedule
	NextRun *time.Time `json:"next_run"`
}

// withNextRun adds each enabled schedule's next run time.
//
// Parameters:
//   - list: the schedules.
//
// Returns:
//   - []scheduleView: the same schedules with next_run filled in (null when disabled).
func withNextRun(list []store.Schedule) []scheduleView {
	out := make([]scheduleView, 0, len(list))
	now := time.Now()
	for _, sc := range list {
		v := scheduleView{Schedule: sc}
		if sc.Enabled {
			from := now
			if sc.LastRun.After(from) {
				from = sc.LastRun
			}
			if t := schedule.NextRun(sc.Cron, sc.Timezone, from); !t.IsZero() {
				v.NextRun = &t
			}
		}
		out = append(out, v)
	}
	return out
}

// listSchedules answers GET /api/schedules.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListSchedules(r.Context(), 0)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, withNextRun(list))
}

// createSchedule answers POST /api/schedules with body
// {"device_id", "cron", "timezone", "enabled", "verify"}.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID int64  `json:"device_id"`
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
		Enabled  *bool  `json:"enabled"`
		Verify   *bool  `json:"verify"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Timezone == "" {
		st, _ := s.Store.GetSettings(r.Context())
		body.Timezone = st.Timezone
	}
	body.Cron = strings.TrimSpace(body.Cron)
	if err := schedule.Validate(body.Cron, body.Timezone); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sc := store.Schedule{DeviceID: body.DeviceID, Cron: body.Cron, Timezone: body.Timezone, Enabled: true, Verify: true}
	if body.Enabled != nil {
		sc.Enabled = *body.Enabled
	}
	if body.Verify != nil {
		sc.Verify = *body.Verify
	}
	id, err := s.Store.CreateSchedule(r.Context(), sc)
	if err != nil {
		s.storeError(w, err)
		return
	}
	s.Scheduler.Reload()
	s.Hub.Publish("schedules", map[string]any{"id": id})
	created, err := s.Store.GetSchedule(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, withNextRun([]store.Schedule{created})[0])
}

// updateSchedule answers PATCH /api/schedules/{id}; the body may contain
// cron, timezone, enabled and verify.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad schedule id")
		return
	}
	var u store.ScheduleUpdate
	if err := readJSON(w, r, &u); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if u.Cron != nil || u.Timezone != nil {
		cur, err := s.Store.GetSchedule(r.Context(), id)
		if err != nil {
			s.storeError(w, err)
			return
		}
		expr, tz := cur.Cron, cur.Timezone
		if u.Cron != nil {
			trimmed := strings.TrimSpace(*u.Cron)
			u.Cron, expr = &trimmed, trimmed
		}
		if u.Timezone != nil {
			tz = *u.Timezone
		}
		if err := schedule.Validate(expr, tz); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := s.Store.UpdateSchedule(r.Context(), id, u); err != nil {
		s.storeError(w, err)
		return
	}
	s.Scheduler.Reload()
	s.Hub.Publish("schedules", map[string]any{"id": id})
	sc, err := s.Store.GetSchedule(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, withNextRun([]store.Schedule{sc})[0])
}

// deleteSchedule answers DELETE /api/schedules/{id}.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad schedule id")
		return
	}
	if err := s.Store.DeleteSchedule(r.Context(), id); err != nil {
		s.storeError(w, err)
		return
	}
	s.Scheduler.Reload()
	s.Hub.Publish("schedules", map[string]any{"deleted": id})
	w.WriteHeader(http.StatusNoContent)
}

// cronPreview answers GET /api/cron/preview?expr=...&tz=... with the next
// five run times, so the UI can show what a schedule means as it's typed.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) cronPreview(w http.ResponseWriter, r *http.Request) {
	expr, tz := r.URL.Query().Get("expr"), r.URL.Query().Get("tz")
	if tz == "" {
		tz = "UTC"
	}
	if err := schedule.Validate(expr, tz); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	runs := []time.Time{}
	t := time.Now()
	for range 5 {
		t = schedule.NextRun(expr, tz, t)
		if t.IsZero() {
			break
		}
		runs = append(runs, t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// startScan answers POST /api/scan by starting a scan now.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) startScan(w http.ResponseWriter, r *http.Request) {
	started := s.Scanner.TriggerScan()
	writeJSON(w, http.StatusAccepted, map[string]any{"started": started, "status": s.Scanner.Status()})
}

// scanStatus answers GET /api/scan with the latest scan's status.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) scanStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Scanner.Status())
}

// listSubnets answers GET /api/subnets with every known subnet and its
// device counts.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) listSubnets(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListSubnets(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// getSettings answers GET /api/settings.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// updateSettings answers PATCH /api/settings with the full settings object.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) updateSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	if err := readJSON(w, r, &st); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if st.ScanIntervalMinutes < 1 || st.ScanIntervalMinutes > 1440 {
		writeError(w, http.StatusBadRequest, "scan interval must be 1-1440 minutes")
		return
	}
	if _, err := time.LoadLocation(st.Timezone); err != nil || st.Timezone == "" {
		writeError(w, http.StatusBadRequest, "unknown time zone")
		return
	}
	if err := s.Store.SaveSettings(r.Context(), st); err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// info answers GET /api/info with read-only facts for the settings screen.
//
// Parameters:
//   - w: the response writer.
//   - r: the request.
//
// Returns: nothing.
func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	type iface struct {
		Name      string `json:"name"`
		IP        string `json:"ip"`
		Subnet    string `json:"subnet"`
		Broadcast string `json:"broadcast"`
		MAC       string `json:"mac"`
	}
	ifs := []iface{}
	for _, i := range s.Ifaces {
		ifs = append(ifs, iface{i.Name, i.IP.String(), i.CIDR(), i.Broadcast.String(), i.MAC.String()})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        s.Version,
		"encrypted":      s.Store.Encrypted(),
		"schema_version": store.LatestVersion(),
		"ping_mode":      s.Pinger.Mode(),
		"vendor_entries": s.OUICount,
		"login_enabled":  s.Password != "",
		"interfaces":     ifs,
	})
}
