-- 001_init.sql: the first version of the reveille schema.
-- Times are stored as Unix seconds (INTEGER) in UTC.

CREATE TABLE subnets (
    id        INTEGER PRIMARY KEY,
    cidr      TEXT NOT NULL UNIQUE,          -- e.g. 192.168.4.0/24
    name      TEXT NOT NULL DEFAULT '',      -- optional friendly name
    interface TEXT NOT NULL DEFAULT '',      -- host interface on this subnet
    mode      TEXT NOT NULL DEFAULT 'full'   -- 'full' (local) or 'remote' (v2)
);

CREATE TABLE devices (
    id                INTEGER PRIMARY KEY,
    mac               TEXT UNIQUE,                   -- aa:bb:cc:dd:ee:ff, lower case
    nickname          TEXT NOT NULL DEFAULT '',
    notes             TEXT NOT NULL DEFAULT '',
    vendor            TEXT NOT NULL DEFAULT '',
    is_randomized_mac INTEGER NOT NULL DEFAULT 0,
    subnet_id         INTEGER REFERENCES subnets(id) ON DELETE SET NULL,
    last_ip           TEXT NOT NULL DEFAULT '',
    first_seen        INTEGER NOT NULL,
    last_seen         INTEGER NOT NULL,
    online            INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX devices_subnet ON devices(subnet_id);

CREATE TABLE addresses (
    device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    ip        TEXT NOT NULL,
    subnet_id INTEGER REFERENCES subnets(id) ON DELETE SET NULL,
    last_seen INTEGER NOT NULL,
    PRIMARY KEY (device_id, ip)
);
CREATE INDEX addresses_ip ON addresses(ip);

CREATE TABLE names (
    device_id INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    source    TEXT NOT NULL,                 -- mdns, ssdp, rdns, netbios, self
    name      TEXT NOT NULL,
    last_seen INTEGER NOT NULL,
    PRIMARY KEY (device_id, source, name)
);

CREATE TABLE services (
    device_id    INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    protocol     TEXT NOT NULL,              -- mdns, ssdp
    service_type TEXT NOT NULL,              -- e.g. _airplay._tcp
    port         INTEGER NOT NULL DEFAULT 0,
    details      TEXT NOT NULL DEFAULT '{}', -- JSON object
    last_seen    INTEGER NOT NULL,
    PRIMARY KEY (device_id, protocol, service_type, port)
);

CREATE TABLE wol_targets (
    device_id         INTEGER PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    broadcast_addr    TEXT NOT NULL DEFAULT '',  -- '' = the subnet's broadcast address
    port              INTEGER NOT NULL DEFAULT 9,
    secureon_password TEXT NOT NULL DEFAULT ''   -- 6 bytes as aa:bb:cc:dd:ee:ff, or ''
);

CREATE TABLE schedules (
    id          INTEGER PRIMARY KEY,
    device_id   INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    cron_expr   TEXT NOT NULL,
    timezone    TEXT NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 1,
    verify      INTEGER NOT NULL DEFAULT 1,
    last_run    INTEGER,
    last_result TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL
);

CREATE TABLE wake_log (
    id             INTEGER PRIMARY KEY,
    device_id      INTEGER REFERENCES devices(id) ON DELETE CASCADE,
    mac            TEXT NOT NULL,
    trigger        TEXT NOT NULL,            -- manual, schedule, api
    sent_at        INTEGER NOT NULL,
    came_online_at INTEGER,
    result         TEXT NOT NULL DEFAULT ''  -- sent, online, no response, error: ...
);
CREATE INDEX wake_log_device ON wake_log(device_id, sent_at);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
