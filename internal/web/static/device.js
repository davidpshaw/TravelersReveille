// device.js: the page for one device.
'use strict';

(() => {
  const { api, el, fill, emptyRow, ago, when, toast, busy, live, timeZones, cronPreview, confirmButton } = lw;
  const id = document.getElementById('main').dataset.deviceId;
  const $ = (x) => document.getElementById(x);
  let device = null;

  /**
   * Builds a <dt>/<dd> pair for the facts list.
   *
   * @param {string} label - The term.
   * @param {...(Node|string|null)} value - The description (one or more parts).
   * @returns {Node[]} The two elements.
   */
  function fact(label, ...value) {
    return [el('dt', null, label), el('dd', null, ...value)];
  }

  /**
   * Shows the device's details, names, addresses and services.
   *
   * @param {object} d - The device from /api/devices/{id}.
   * @returns {void}
   */
  function showDevice(d) {
    // Empty lists are left out of the JSON, so default them here.
    d.names = d.names || [];
    d.addresses = d.addresses || [];
    d.services = d.services || [];
    device = d;
    document.title = d.display_name + ' · Traveler\'s Reveille';
    $('title').textContent = d.display_name;
    $('dot').className = d.online ? 'dot on' : 'dot';
    // Don't overwrite a field the user is editing.
    if (document.activeElement !== $('nickname')) $('nickname').value = d.nickname;
    if (document.activeElement !== $('notes')) $('notes').value = d.notes;
    if (!$('wol-form').contains(document.activeElement)) {
      $('wol-port').value = d.wol.port || 9;
      $('wol-broadcast').value = d.wol.broadcast;
      $('secureon').value = d.wol.secureon;
    }

    fill($('facts'),
      fact('Status', d.online ? 'Online' : 'Offline, last seen ' + ago(d.last_seen)),
      fact('IP address', el('span', { class: 'mono' }, d.ip || '—')),
      fact('MAC address', el('span', { class: 'mono' }, d.mac),
        d.randomized_mac ? el('span', { class: 'badge', title: 'Private (randomized) address; the device may change it' }, 'private') : null),
      fact('Vendor', d.vendor || '—'),
      fact('Subnet', d.subnet || '—'),
      fact('First seen', when(d.first_seen)));

    fill($('names'), d.names.length ? d.names.map((n) =>
      el('tr', null, el('td', null, n.source), el('td', null, n.name), el('td', null, ago(n.last_seen)))) : emptyRow(3, 'No names reported.'));
    fill($('addresses'), d.addresses.length ? d.addresses.map((a) =>
      el('tr', null, el('td', { class: 'mono' }, a.ip), el('td', null, ago(a.last_seen)))) : emptyRow(2, 'None yet.'));
    fill($('services'), d.services.length ? d.services.map((s) =>
      el('tr', null, el('td', null, s.protocol), el('td', { class: 'mono' }, s.type), el('td', null, s.port || '—'),
        el('td', { class: 'small' }, Object.entries(s.details || {}).map(([k, v]) => `${k}=${v}`).join(', ') || '—'))) : emptyRow(4, 'No services advertised.'));
  }

  /**
   * Builds the table row for one of this device's schedules.
   *
   * @param {object} s - A schedule with next_run, from the API.
   * @returns {HTMLTableRowElement} The row.
   */
  function scheduleRow(s) {
    const toggle = el('input', { type: 'checkbox', checked: s.enabled, 'aria-label': 'Enabled' });
    toggle.addEventListener('change', async () => {
      try {
        await api('PATCH', `/api/schedules/${s.id}`, { enabled: toggle.checked });
        load();
      } catch (e) { toast(e.message, true); toggle.checked = !toggle.checked; }
    });
    const del = el('button', { type: 'button', class: 'small danger' }, 'Delete');
    confirmButton(del, 'Sure?', async () => { await api('DELETE', `/api/schedules/${s.id}`); load(); });
    return el('tr', null,
      el('td', null, el('code', null, s.cron), el('span', { class: 'sub' }, s.timezone)),
      el('td', null, s.next_run ? when(s.next_run, s.timezone) : '—'),
      el('td', null, lw.isZero(s.last_run) ? 'never' : ago(s.last_run), s.last_result ? el('span', { class: 'sub' }, s.last_result) : null),
      el('td', null, toggle),
      el('td', { class: 'right' }, del));
  }

  /**
   * Describes a wake result with a coloured badge.
   *
   * @param {string} result - e.g. "online", "no response", "waiting".
   * @returns {HTMLElement} The badge.
   */
  function resultBadge(result) {
    const cls = result === 'online' ? 'badge ok' : result === 'no response' ? 'badge bad' : 'badge';
    return el('span', { class: cls }, result === 'waiting' ? 'checking…' : result);
  }

  /**
   * Describes how long a woken device took to answer.
   *
   * @param {object} w - A wake history entry.
   * @returns {string|null} e.g. " after 42 s", " (it was already up)", or null.
   */
  function upAfter(w) {
    if (lw.isZero(w.came_online_at)) return null;
    const secs = Math.round((new Date(w.came_online_at) - new Date(w.sent_at)) / 1000);
    return secs < 2 ? ' (it was already up)' : ` after ${secs} s`;
  }

  /**
   * Reloads the wake history table.
   *
   * @returns {Promise<void>}
   */
  async function loadWakes() {
    const list = await api('GET', `/api/devices/${id}/wakes`);
    fill($('wakes'), list.length ? list.map((w) => el('tr', null,
      el('td', null, when(w.sent_at)), el('td', null, w.trigger),
      el('td', null, resultBadge(w.result), upAfter(w)))) : emptyRow(3, 'Never woken from here.'));
  }

  /**
   * Reloads everything on the page.
   *
   * @returns {Promise<void>}
   */
  async function load() {
    try {
      const res = await api('GET', `/api/devices/${id}`);
      showDevice(res.device);
      fill($('schedules'), res.schedules.length ? res.schedules.map(scheduleRow) : emptyRow(5, 'No schedules for this device.'));
      await loadWakes();
    } catch (e) {
      if (e.message === 'not found') {
        fill($('main'), el('p', null, 'This device no longer exists. ', el('a', { href: '/' }, 'Back to all devices')));
      } else {
        toast(e.message, true);
      }
    }
  }

  $('wake').addEventListener('click', () => busy($('wake'), async () => {
    const verify = $('verify').checked;
    const res = await api('POST', `/api/devices/${id}/wake?verify=${verify}`);
    $('wake-status').textContent = res.result === 'waiting'
      ? 'Wake packet sent. Checking every 5 seconds for up to 3 minutes…'
      : 'Wake packet sent.';
    loadWakes();
  }));

  $('details-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    try {
      const res = await api('PATCH', `/api/devices/${id}`, { nickname: $('nickname').value, notes: $('notes').value });
      showDevice(res.device);
      toast('Saved');
    } catch (e) { toast(e.message, true); }
  });

  $('wol-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    try {
      const res = await api('PATCH', `/api/devices/${id}`, {
        wol_port: Number($('wol-port').value), wol_broadcast: $('wol-broadcast').value, secureon: $('secureon').value,
      });
      showDevice(res.device);
      toast('Saved');
    } catch (e) { toast(e.message, true); }
  });

  $('schedule-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    try {
      await api('POST', '/api/schedules', {
        device_id: Number(id), cron: $('cron').value, timezone: $('tz').value, verify: $('sched-verify').checked,
      });
      $('cron').value = '';
      $('cron').dispatchEvent(new Event('input'));
      toast('Schedule added');
      load();
    } catch (e) { toast(e.message, true); }
  });

  confirmButton($('delete'), 'Click again to forget it', async () => {
    await api('DELETE', `/api/devices/${id}`);
    location.href = '/';
  });

  api('GET', '/api/settings').then((st) => timeZones($('tz'), st.timezone)).catch(() => timeZones($('tz'), 'UTC'));
  cronPreview($('cron'), $('tz'), $('cron-preview'));

  live({
    devices: (d) => {
      if (d && d.deleted && d.deleted.includes(Number(id))) { location.href = '/'; return; }
      if (!d || !d.changed || d.changed.includes(Number(id)) || (d.offline && d.offline.includes(Number(id)))) load();
    },
    wake: (w) => {
      if (!w || w.device_id !== Number(id)) return;
      loadWakes();
      if (w.result === 'online') $('wake-status').textContent = `${device ? device.display_name : 'The device'} is up.`;
      if (w.result === 'no response') $('wake-status').textContent = 'No response after 3 minutes. Check that Wake-on-LAN is enabled in its BIOS and network adapter settings.';
    },
    schedules: load,
  }, load);
  load();
})();
