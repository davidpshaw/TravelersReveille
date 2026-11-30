package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ErrNotFound is returned when a requested row doesn't exist.
var ErrNotFound = errors.New("not found")

// Name is one name a protocol reported for a device.
type Name struct {
	Source   string    `json:"source"`
	Name     string    `json:"name"`
	LastSeen time.Time `json:"last_seen"`
}

// Service is one service a device advertised, e.g. AirPlay over mDNS.
type Service struct {
	Protocol string            `json:"protocol"`
	Type     string            `json:"type"`
	Port     int               `json:"port"`
	Details  map[string]string `json:"details"`
	LastSeen time.Time         `json:"last_seen"`
}

// Address is one IP address a device has used.
type Address struct {
	IP       string    `json:"ip"`
	LastSeen time.Time `json:"last_seen"`
}

// WOLSettings are a device's Wake-on-LAN options.
type WOLSettings struct {
	// Broadcast is the address to send to; "" means the subnet's broadcast address.
	Broadcast string `json:"broadcast"`
	// Port is the UDP port, usually 9 (sometimes 7).
	Port int `json:"port"`
	// SecureOn is an optional 6-byte password, written like a MAC address.
	SecureOn string `json:"secureon"`
}

// Device is one physical device, as shown in the UI and API.
type Device struct {
	ID          int64       `json:"id"`
	MAC         string      `json:"mac"`
	DisplayName string      `json:"display_name"`
	Nickname    string      `json:"nickname"`
	Notes       string      `json:"notes"`
	Vendor      string      `json:"vendor"`
	Randomized  bool        `json:"randomized_mac"`
	Subnet      string      `json:"subnet"`
	IP          string      `json:"ip"`
	FirstSeen   time.Time   `json:"first_seen"`
	LastSeen    time.Time   `json:"last_seen"`
	Online      bool        `json:"online"`
	WOL         WOLSettings `json:"wol"`
	// The fields below are filled only by GetDevice.
	Names     []Name    `json:"names,omitempty"`
	Services  []Service `json:"services,omitempty"`
	Addresses []Address `json:"addresses,omitempty"`
}

// Sighting is everything one protocol learned about one device in one go.
// The discovery package produces these and ApplySightings stores them.
type Sighting struct {
	MAC        string // lower-case aa:bb:cc:dd:ee:ff; required
	IP         string
	Subnet     string // CIDR of the subnet it was seen on
	Interface  string // host interface it was seen through
	Vendor     string
	Randomized bool
	Names      []Name
	Services   []Service
	At         time.Time
}

// nameRank orders name sources for picking a display name: a lower number
// wins. "mdns" is a Bonjour instance name such as "David's MacBook Pro";
// "mdns-host" is a hostname such as "Davids-MBP.local".
var nameRank = map[string]int{"mdns": 1, "ssdp": 2, "mdns-host": 3, "netbios": 4, "rdns": 5, "self": 6}

// displayName picks the best name to show for a device: its nickname, then a
// name from the most trusted protocol (newest first on a tie), then its IP.
//
// Parameters:
//   - d: the device (its Nickname, IP and MAC are used).
//   - names: every name reported for it.
//
// Returns:
//   - string: the name to show.
func displayName(d Device, names []Name) string {
	if d.Nickname != "" {
		return d.Nickname
	}
	var best *Name
	bestRank := 99
	for i := range names {
		n := &names[i]
		r, ok := nameRank[n.Source]
		if !ok {
			r = 50
		}
		better := r < bestRank ||
			(r == bestRank && (n.LastSeen.After(best.LastSeen) ||
				(n.LastSeen.Equal(best.LastSeen) && n.Name < best.Name)))
		if better {
			best, bestRank = n, r
		}
	}
	if best != nil {
		return best.Name
	}
	if d.IP != "" {
		return d.IP
	}
	return d.MAC
}

// unix converts a time to Unix seconds for storage.
//
// Parameters:
//   - t: the time.
//
// Returns:
//   - int64: seconds since 1970 UTC.
func unix(t time.Time) int64 {
	return t.Unix()
}

// fromUnix converts stored Unix seconds back to a time.
//
// Parameters:
//   - s: seconds since 1970 UTC.
//
// Returns:
//   - time.Time: the time in UTC (zero time for 0).
func fromUnix(s int64) time.Time {
	if s == 0 {
		return time.Time{}
	}
	return time.Unix(s, 0).UTC()
}

// deviceColumns is the column list shared by every device query, in the
// order scanDevice reads them.
const deviceColumns = `d.id, coalesce(d.mac,''), d.nickname, d.notes, d.vendor, d.is_randomized_mac,
	coalesce(s.cidr,''), d.last_ip, d.first_seen, d.last_seen, d.online,
	coalesce(w.broadcast_addr,''), coalesce(w.port,9), coalesce(w.secureon_password,'')`

// deviceFrom is the FROM clause matching deviceColumns.
const deviceFrom = ` FROM devices d
	LEFT JOIN subnets s ON s.id = d.subnet_id
	LEFT JOIN wol_targets w ON w.device_id = d.id`

// scanDevice reads one row produced by a deviceColumns query.
//
// Parameters:
//   - row: the row scanner (*sql.Row or *sql.Rows).
//
// Returns:
//   - Device: the device, without names, services or addresses.
//   - error: non-nil if the row can't be read.
func scanDevice(row interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var first, last int64
	err := row.Scan(&d.ID, &d.MAC, &d.Nickname, &d.Notes, &d.Vendor, &d.Randomized,
		&d.Subnet, &d.IP, &first, &last, &d.Online,
		&d.WOL.Broadcast, &d.WOL.Port, &d.WOL.SecureOn)
	d.FirstSeen, d.LastSeen = fromUnix(first), fromUnix(last)
	return d, err
}

// DeviceFilter narrows ListDevices.
type DeviceFilter struct {
	// Online, when non-nil, keeps only online (true) or offline (false) devices.
	Online *bool
	// Query keeps devices whose nickname, any name, IP, MAC or vendor contains it.
	Query string
	// Subnet keeps devices on this CIDR, when non-empty.
	Subnet string
}

// ListDevices returns every device matching the filter, each with its
// display name worked out, sorted with online devices first, then by name.
//
// Parameters:
//   - ctx: cancels the query.
//   - f: the filter; the zero value returns everything.
//
// Returns:
//   - []Device: the matching devices (never nil).
//   - error: non-nil if the query fails.
func (s *Store) ListDevices(ctx context.Context, f DeviceFilter) ([]Device, error) {
	q := "SELECT " + deviceColumns + deviceFrom + " WHERE 1=1"
	var args []any
	if f.Online != nil {
		q += " AND d.online = ?"
		args = append(args, *f.Online)
	}
	if f.Subnet != "" {
		q += " AND s.cidr = ?"
		args = append(args, f.Subnet)
	}
	if f.Query != "" {
		like := "%" + strings.ToLower(f.Query) + "%"
		q += ` AND (lower(d.nickname) LIKE ? OR lower(d.last_ip) LIKE ? OR lower(coalesce(d.mac,'')) LIKE ?
			OR lower(d.vendor) LIKE ? OR EXISTS (SELECT 1 FROM names n WHERE n.device_id = d.id AND lower(n.name) LIKE ?))`
		args = append(args, like, like, like, like, like)
	}

	rows, err := s.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	names, err := s.allNames(ctx)
	if err != nil {
		return nil, err
	}
	for i := range devices {
		devices[i].DisplayName = displayName(devices[i], names[devices[i].ID])
	}
	sort.SliceStable(devices, func(i, j int) bool {
		if devices[i].Online != devices[j].Online {
			return devices[i].Online
		}
		return strings.ToLower(devices[i].DisplayName) < strings.ToLower(devices[j].DisplayName)
	})
	return devices, nil
}

// allNames loads every stored name, grouped by device ID.
//
// Parameters:
//   - ctx: cancels the query.
//
// Returns:
//   - map[int64][]Name: names keyed by device ID.
//   - error: non-nil if the query fails.
func (s *Store) allNames(ctx context.Context) (map[int64][]Name, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT device_id, source, name, last_seen FROM names`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Name{}
	for rows.Next() {
		var id, seen int64
		var n Name
		if err := rows.Scan(&id, &n.Source, &n.Name, &seen); err != nil {
			return nil, err
		}
		n.LastSeen = fromUnix(seen)
		out[id] = append(out[id], n)
	}
	return out, rows.Err()
}

// GetDevice returns one device with its names, services and addresses.
//
// Parameters:
//   - ctx: cancels the queries.
//   - id: the device ID.
//
// Returns:
//   - Device: the full device record.
//   - error: ErrNotFound if there is no such device, or a query error.
func (s *Store) GetDevice(ctx context.Context, id int64) (Device, error) {
	d, err := scanDevice(s.r.QueryRowContext(ctx, "SELECT "+deviceColumns+deviceFrom+" WHERE d.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}

	d.Names, err = queryList(ctx, s.r, `SELECT source, name, last_seen FROM names WHERE device_id = ? ORDER BY source, name`,
		func(r *sql.Rows) (Name, error) {
			var n Name
			var seen int64
			err := r.Scan(&n.Source, &n.Name, &seen)
			n.LastSeen = fromUnix(seen)
			return n, err
		}, id)
	if err != nil {
		return d, err
	}
	d.Services, err = queryList(ctx, s.r, `SELECT protocol, service_type, port, details, last_seen FROM services WHERE device_id = ? ORDER BY protocol, service_type`,
		func(r *sql.Rows) (Service, error) {
			var sv Service
			var details string
			var seen int64
			err := r.Scan(&sv.Protocol, &sv.Type, &sv.Port, &details, &seen)
			sv.LastSeen = fromUnix(seen)
			sv.Details = map[string]string{}
			_ = json.Unmarshal([]byte(details), &sv.Details)
			return sv, err
		}, id)
	if err != nil {
		return d, err
	}
	d.Addresses, err = queryList(ctx, s.r, `SELECT ip, last_seen FROM addresses WHERE device_id = ? ORDER BY last_seen DESC`,
		func(r *sql.Rows) (Address, error) {
			var a Address
			var seen int64
			err := r.Scan(&a.IP, &seen)
			a.LastSeen = fromUnix(seen)
			return a, err
		}, id)
	d.DisplayName = displayName(d, d.Names)
	return d, err
}

// queryList runs a query and converts every row with scan.
//
// Parameters:
//   - ctx: cancels the query.
//   - db: the pool to query.
//   - q: the SQL.
//   - scan: turns the current row into a T.
//   - args: the query's parameters.
//
// Returns:
//   - []T: one value per row (never nil).
//   - error: non-nil if the query or a scan fails.
func queryList[T any](ctx context.Context, db *sql.DB, q string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeviceUpdate holds the editable fields of a device. Nil fields are left as they are.
type DeviceUpdate struct {
	Nickname     *string `json:"nickname"`
	Notes        *string `json:"notes"`
	WOLBroadcast *string `json:"wol_broadcast"`
	WOLPort      *int    `json:"wol_port"`
	SecureOn     *string `json:"secureon"`
}

// UpdateDevice saves the user-editable fields of a device.
//
// Parameters:
//   - ctx: cancels the write.
//   - id: the device ID.
//   - u: the fields to change; nil fields are left alone.
//
// Returns:
//   - error: ErrNotFound if there is no such device, or a write error.
func (s *Store) UpdateDevice(ctx context.Context, id int64, u DeviceUpdate) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRow(`SELECT count(*) FROM devices WHERE id = ?`, id).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrNotFound
		}
		if u.Nickname != nil {
			if _, err := tx.Exec(`UPDATE devices SET nickname = ? WHERE id = ?`, strings.TrimSpace(*u.Nickname), id); err != nil {
				return err
			}
		}
		if u.Notes != nil {
			if _, err := tx.Exec(`UPDATE devices SET notes = ? WHERE id = ?`, *u.Notes, id); err != nil {
				return err
			}
		}
		if u.WOLBroadcast == nil && u.WOLPort == nil && u.SecureOn == nil {
			return nil
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO wol_targets (device_id) VALUES (?)`, id); err != nil {
			return err
		}
		if u.WOLBroadcast != nil {
			if _, err := tx.Exec(`UPDATE wol_targets SET broadcast_addr = ? WHERE device_id = ?`, strings.TrimSpace(*u.WOLBroadcast), id); err != nil {
				return err
			}
		}
		if u.WOLPort != nil {
			if _, err := tx.Exec(`UPDATE wol_targets SET port = ? WHERE device_id = ?`, *u.WOLPort, id); err != nil {
				return err
			}
		}
		if u.SecureOn != nil {
			if _, err := tx.Exec(`UPDATE wol_targets SET secureon_password = ? WHERE device_id = ?`, strings.ToLower(strings.TrimSpace(*u.SecureOn)), id); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteDevice forgets a device and everything recorded about it. If it is
// still on the network, the next scan will add it again (without its nickname).
//
// Parameters:
//   - ctx: cancels the write.
//   - id: the device ID.
//
// Returns:
//   - error: ErrNotFound if there is no such device, or a write error.
func (s *Store) DeleteDevice(ctx context.Context, id int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM devices WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ApplySightings records what discovery found, in one transaction.
//
// For each sighting it creates the device if its MAC is new, or updates its
// IP, subnet, last-seen time and online flag, then adds its address, names
// and services.
//
// Parameters:
//   - ctx: cancels the write.
//   - sightings: what was seen; entries without a MAC are skipped.
//
// Returns:
//   - []int64: IDs of devices that are new, came online, or changed IP.
//   - error: non-nil if the write fails (nothing is saved then).
func (s *Store) ApplySightings(ctx context.Context, sightings []Sighting) ([]int64, error) {
	var changed []int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		changed = changed[:0]
		seen := map[int64]bool{}
		for _, sg := range sightings {
			if sg.MAC == "" {
				continue
			}
			id, didChange, err := applySighting(tx, sg)
			if err != nil {
				return fmt.Errorf("device %s: %w", sg.MAC, err)
			}
			if didChange && !seen[id] {
				seen[id] = true
				changed = append(changed, id)
			}
		}
		return nil
	})
	return changed, err
}

// applySighting stores one sighting inside an open transaction.
//
// Parameters:
//   - tx: the transaction.
//   - sg: the sighting; MAC must be set.
//
// Returns:
//   - int64: the device ID.
//   - bool: true if the device is new, came online, or changed IP.
//   - error: non-nil if a statement fails.
func applySighting(tx *sql.Tx, sg Sighting) (int64, bool, error) {
	at := unix(sg.At)
	if at == 0 {
		at = unix(time.Now())
	}
	subnetID, err := subnetID(tx, sg.Subnet, sg.Interface)
	if err != nil {
		return 0, false, err
	}

	var id int64
	var online bool
	var lastIP string
	err = tx.QueryRow(`SELECT id, online, last_ip FROM devices WHERE mac = ?`, sg.MAC).Scan(&id, &online, &lastIP)
	changed := false
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.Exec(`INSERT INTO devices (mac, vendor, is_randomized_mac, subnet_id, last_ip, first_seen, last_seen, online)
			VALUES (?, ?, ?, ?, ?, ?, ?, 1)`, sg.MAC, sg.Vendor, sg.Randomized, subnetID, sg.IP, at, at)
		if err != nil {
			return 0, false, err
		}
		id, _ = res.LastInsertId()
		changed = true
	case err != nil:
		return 0, false, err
	default:
		changed = !online || (sg.IP != "" && sg.IP != lastIP)
		ip := sg.IP
		if ip == "" {
			ip = lastIP
		}
		_, err = tx.Exec(`UPDATE devices SET last_seen = max(last_seen, ?), online = 1, last_ip = ?,
			subnet_id = coalesce(?, subnet_id), vendor = CASE WHEN ? != '' THEN ? ELSE vendor END
			WHERE id = ?`, at, ip, subnetID, sg.Vendor, sg.Vendor, id)
		if err != nil {
			return 0, false, err
		}
	}

	if sg.IP != "" {
		if _, err := tx.Exec(`INSERT INTO addresses (device_id, ip, subnet_id, last_seen) VALUES (?, ?, ?, ?)
			ON CONFLICT(device_id, ip) DO UPDATE SET last_seen = max(last_seen, excluded.last_seen), subnet_id = excluded.subnet_id`,
			id, sg.IP, subnetID, at); err != nil {
			return 0, false, err
		}
	}
	for _, n := range sg.Names {
		if strings.TrimSpace(n.Name) == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO names (device_id, source, name, last_seen) VALUES (?, ?, ?, ?)
			ON CONFLICT(device_id, source, name) DO UPDATE SET last_seen = max(last_seen, excluded.last_seen)`,
			id, n.Source, strings.TrimSpace(n.Name), at); err != nil {
			return 0, false, err
		}
	}
	for _, sv := range sg.Services {
		details, _ := json.Marshal(sv.Details)
		if sv.Details == nil {
			details = []byte("{}")
		}
		if _, err := tx.Exec(`INSERT INTO services (device_id, protocol, service_type, port, details, last_seen) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(device_id, protocol, service_type, port) DO UPDATE SET details = excluded.details, last_seen = max(last_seen, excluded.last_seen)`,
			id, sv.Protocol, sv.Type, sv.Port, string(details), at); err != nil {
			return 0, false, err
		}
	}
	return id, changed, nil
}

// subnetID finds or creates the subnets row for a CIDR.
//
// Parameters:
//   - tx: the transaction.
//   - cidr: the subnet, e.g. "192.168.4.0/24"; "" means unknown.
//   - iface: the host interface on that subnet, recorded for display.
//
// Returns:
//   - any: the row ID as int64, or nil when cidr is "" (stored as SQL NULL).
//   - error: non-nil if a statement fails.
func subnetID(tx *sql.Tx, cidr, iface string) (any, error) {
	if cidr == "" {
		return nil, nil
	}
	if _, err := tx.Exec(`INSERT INTO subnets (cidr, interface) VALUES (?, ?)
		ON CONFLICT(cidr) DO UPDATE SET interface = CASE WHEN excluded.interface != '' THEN excluded.interface ELSE interface END`, cidr, iface); err != nil {
		return nil, err
	}
	var id int64
	err := tx.QueryRow(`SELECT id FROM subnets WHERE cidr = ?`, cidr).Scan(&id)
	return id, err
}

// MarkOffline sets online = 0 for devices on the given subnets that have not
// been seen since a time (normally the start of the scan that just finished).
//
// Parameters:
//   - ctx: cancels the write.
//   - subnets: the CIDRs that were scanned; devices elsewhere are left alone.
//   - before: devices last seen before this time are marked offline.
//
// Returns:
//   - []int64: IDs of devices that just went offline.
//   - error: non-nil if the write fails.
func (s *Store) MarkOffline(ctx context.Context, subnets []string, before time.Time) ([]int64, error) {
	if len(subnets) == 0 {
		return nil, nil
	}
	var ids []int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		ids = ids[:0]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(subnets)), ",")
		args := []any{unix(before)}
		for _, c := range subnets {
			args = append(args, c)
		}
		rows, err := tx.Query(`UPDATE devices SET online = 0
			WHERE online = 1 AND last_seen < ? AND subnet_id IN (SELECT id FROM subnets WHERE cidr IN (`+ph+`))
			RETURNING id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

// DeviceByMAC finds a device by hardware address.
//
// Parameters:
//   - ctx: cancels the query.
//   - mac: the address, lower-case with colons.
//
// Returns:
//   - Device: the device (without names, services or addresses).
//   - error: ErrNotFound if no device has that MAC.
func (s *Store) DeviceByMAC(ctx context.Context, mac string) (Device, error) {
	d, err := scanDevice(s.r.QueryRowContext(ctx, "SELECT "+deviceColumns+deviceFrom+" WHERE d.mac = ?", mac))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// Subnet is one subnet the app has seen devices on.
type Subnet struct {
	ID        int64  `json:"id"`
	CIDR      string `json:"cidr"`
	Name      string `json:"name"`
	Interface string `json:"interface"`
	Mode      string `json:"mode"`
	Devices   int    `json:"devices"`
	Online    int    `json:"online"`
}

// ListSubnets returns every known subnet with device counts.
//
// Parameters:
//   - ctx: cancels the query.
//
// Returns:
//   - []Subnet: the subnets, sorted by CIDR.
//   - error: non-nil if the query fails.
func (s *Store) ListSubnets(ctx context.Context) ([]Subnet, error) {
	return queryList(ctx, s.r, `SELECT s.id, s.cidr, s.name, s.interface, s.mode,
			count(d.id), coalesce(sum(d.online),0)
		FROM subnets s LEFT JOIN devices d ON d.subnet_id = s.id
		GROUP BY s.id ORDER BY s.cidr`,
		func(r *sql.Rows) (Subnet, error) {
			var sn Subnet
			err := r.Scan(&sn.ID, &sn.CIDR, &sn.Name, &sn.Interface, &sn.Mode, &sn.Devices, &sn.Online)
			return sn, err
		})
}
