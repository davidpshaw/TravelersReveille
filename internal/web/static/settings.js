// settings.js: the settings and status page.
'use strict';

(() => {
  const { api, el, fill, emptyRow, toast, busy, live, timeZones, scanText } = lw;
  const $ = (x) => document.getElementById(x);
  let info = null;
  let lastScan = null;

  /**
   * Shows the read-only status facts.
   *
   * @returns {void}
   */
  function showInfo() {
    if (!info) return;
    const pair = (k, v) => [el('dt', null, k), el('dd', null, v)];
    fill($('info'),
      pair('Version', info.version),
      pair('Database', info.encrypted ? 'Encrypted (SQLCipher)' : 'Not encrypted'),
      pair('Schema version', String(info.schema_version)),
      pair('Login', info.login_enabled ? 'Password required' : 'Open to anyone on the LAN'),
      pair('Wake check', info.ping_mode),
      pair('Vendor list', info.vendor_entries ? `${info.vendor_entries.toLocaleString()} entries` : 'Not loaded (vendors will be blank)'),
      pair('Scan', lastScan ? scanText(lastScan) : '…'));
  }

  /**
   * Loads the settings form, status facts and interface list.
   *
   * @returns {Promise<void>}
   */
  async function load() {
    const [st, inf, scan] = await Promise.all([api('GET', '/api/settings'), api('GET', '/api/info'), api('GET', '/api/scan')]);
    $('interval').value = st.scan_interval_minutes;
    $('mdns').checked = st.mdns;
    $('ssdp').checked = st.ssdp;
    $('rdns').checked = st.rdns;
    timeZones($('tz'), st.timezone);
    info = inf;
    lastScan = scan;
    showInfo();
    fill($('ifaces'), inf.interfaces.length ? inf.interfaces.map((i) => el('tr', null,
      el('td', null, i.name), el('td', { class: 'mono' }, i.ip), el('td', { class: 'mono' }, i.subnet),
      el('td', { class: 'mono' }, i.broadcast), el('td', { class: 'mono' }, i.mac))) : emptyRow(5, 'None'));
  }

  $('settings-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    try {
      await api('PATCH', '/api/settings', {
        scan_interval_minutes: Number($('interval').value),
        mdns: $('mdns').checked, ssdp: $('ssdp').checked, rdns: $('rdns').checked,
        timezone: $('tz').value,
      });
      toast('Saved. The new scan interval starts after the next scan.');
    } catch (e) { toast(e.message, true); }
  });

  $('scan-now').addEventListener('click', () => busy($('scan-now'), async () => {
    const res = await api('POST', '/api/scan');
    toast(res.started ? 'Scan started' : 'A scan is already running');
  }));

  live({ scan: (st) => { lastScan = st; showInfo(); $('scan-now').disabled = st.running; } }, () => load().catch(() => {}));
  load().catch((e) => toast(e.message, true));
})();
