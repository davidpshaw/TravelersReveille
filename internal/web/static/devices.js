// devices.js: the device list page.
'use strict';

(() => {
  const { api, el, fill, emptyRow, ago, toast, busy, debounce, live, scanText } = lw;
  const rows = document.getElementById('rows');
  const q = document.getElementById('q');
  const filter = document.getElementById('filter');
  const subnet = document.getElementById('subnet');
  const count = document.getElementById('count');
  const scanStatus = document.getElementById('scan-status');
  const scanBtn = document.getElementById('scan-now');

  /**
   * Builds the table row for one device.
   *
   * @param {object} d - A device from /api/devices.
   * @returns {HTMLTableRowElement} The row.
   */
  function deviceRow(d) {
    const wakeBtn = el('button', { type: 'button', class: 'small', title: 'Send a Wake-on-LAN packet' }, 'Wake');
    wakeBtn.addEventListener('click', () => busy(wakeBtn, async () => {
      await api('POST', `/api/devices/${d.id}/wake`);
      toast(`Wake packet sent to ${d.display_name}`);
    }));
    return el('tr', { dataset: { id: d.id } },
      el('td', { class: 'dotcol' }, el('span', { class: d.online ? 'dot on' : 'dot', title: d.online ? 'Online' : 'Offline' })),
      el('td', { class: 'name' }, el('a', { href: `/devices/${d.id}` }, d.display_name),
        d.vendor ? el('span', { class: 'sub show-sm' }, d.vendor) : null),
      el('td', { class: 'mono' }, d.ip || '—'),
      el('td', { class: 'mono hide-sm' }, d.mac, d.randomized_mac ? el('span', { class: 'badge', title: 'Private (randomized) MAC address; may change' }, 'private') : null),
      el('td', { class: 'hide-sm' }, d.vendor || el('span', { class: 'muted' }, '—')),
      el('td', { class: 'hide-sm', title: d.last_seen }, d.online ? 'now' : ago(d.last_seen)),
      el('td', { class: 'right' }, wakeBtn));
  }

  /**
   * Reloads the device list using the current search and filters.
   *
   * @returns {Promise<void>}
   */
  async function load() {
    const params = new URLSearchParams();
    if (q.value.trim()) params.set('q', q.value.trim());
    if (filter.value) params.set('online', filter.value);
    if (subnet.value) params.set('subnet', subnet.value);
    try {
      const devices = await api('GET', '/api/devices?' + params);
      const online = devices.filter((d) => d.online).length;
      count.textContent = `${devices.length} shown · ${online} online`;
      fill(rows, devices.length ? devices.map(deviceRow) : emptyRow(7, 'No devices match. Try a scan, or clear the filters.'));
    } catch (e) {
      fill(rows, emptyRow(7, 'Could not load devices: ' + e.message));
    }
  }

  /**
   * Refreshes the subnet filter options, keeping the current choice.
   *
   * @returns {Promise<void>}
   */
  async function loadSubnets() {
    const list = await api('GET', '/api/subnets');
    const current = subnet.value;
    fill(subnet, el('option', { value: '' }, 'All subnets'),
      list.map((s) => el('option', { value: s.cidr, selected: s.cidr === current },
        `${s.cidr}${s.interface ? ' (' + s.interface + ')' : ''}`)));
    subnet.hidden = list.length < 2;
  }

  /**
   * Shows a scan status in the page header.
   *
   * @param {object} st - The status from /api/scan or a "scan" event.
   * @returns {void}
   */
  function showScan(st) {
    scanStatus.textContent = scanText(st);
    scanBtn.disabled = st.running;
  }

  scanBtn.addEventListener('click', () => busy(scanBtn, async () => {
    const res = await api('POST', '/api/scan');
    showScan(res.started ? { ...res.status, running: true } : res.status);
  }));

  document.getElementById('wake-mac-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const input = document.getElementById('wake-mac');
    try {
      await api('POST', '/api/wake', { mac: input.value.trim() });
      toast('Wake packet sent to ' + input.value.trim());
      input.value = '';
    } catch (e) {
      toast(e.message, true);
    }
  });

  q.addEventListener('input', debounce(load, 250));
  filter.addEventListener('change', load);
  subnet.addEventListener('change', load);

  const refresh = () => { load(); loadSubnets().catch(() => {}); api('GET', '/api/scan').then(showScan).catch(() => {}); };
  const reloadSoon = debounce(load, 500);
  live({
    devices: reloadSoon,
    scan: (st) => { showScan(st); if (!st.running) loadSubnets().catch(() => {}); },
    wake: reloadSoon,
  }, refresh);
  refresh();
})();
