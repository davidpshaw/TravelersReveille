// schedules.js: the page listing every schedule.
'use strict';

(() => {
  const { api, el, fill, emptyRow, ago, when, toast, live, timeZones, cronPreview, confirmButton, isZero } = lw;
  const $ = (x) => document.getElementById(x);

  /**
   * Builds the table row for one schedule.
   *
   * @param {object} s - A schedule with next_run, from the API.
   * @returns {HTMLTableRowElement} The row.
   */
  function row(s) {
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
      el('td', null, el('a', { href: `/devices/${s.device_id}` }, s.device_name)),
      el('td', null, el('code', null, s.cron)),
      el('td', null, s.timezone.replaceAll('_', ' ')),
      el('td', null, s.next_run ? when(s.next_run, s.timezone) : '—'),
      el('td', null, isZero(s.last_run) ? 'never' : ago(s.last_run), s.last_result ? el('span', { class: 'sub' }, s.last_result) : null),
      el('td', null, toggle),
      el('td', { class: 'right' }, del));
  }

  /**
   * Reloads the schedule table.
   *
   * @returns {Promise<void>}
   */
  async function load() {
    try {
      const list = await api('GET', '/api/schedules');
      fill($('rows'), list.length ? list.map(row) : emptyRow(7, 'No schedules yet. Add one below or from a device page.'));
    } catch (e) {
      fill($('rows'), emptyRow(7, 'Could not load schedules: ' + e.message));
    }
  }

  /**
   * Fills the device picker, nicknamed devices first.
   *
   * @returns {Promise<void>}
   */
  async function loadDevices() {
    const devices = await api('GET', '/api/devices');
    devices.sort((a, b) => (b.nickname ? 1 : 0) - (a.nickname ? 1 : 0) || a.display_name.localeCompare(b.display_name));
    fill($('device'), devices.map((d) => el('option', { value: d.id }, `${d.display_name} (${d.mac})`)));
  }

  $('schedule-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    try {
      await api('POST', '/api/schedules', {
        device_id: Number($('device').value), cron: $('cron').value, timezone: $('tz').value, verify: $('verify').checked,
      });
      $('cron').value = '';
      $('cron').dispatchEvent(new Event('input'));
      toast('Schedule added');
      load();
    } catch (e) { toast(e.message, true); }
  });

  api('GET', '/api/settings').then((st) => timeZones($('tz'), st.timezone)).catch(() => timeZones($('tz'), 'UTC'));
  cronPreview($('cron'), $('tz'), $('cron-preview'));
  loadDevices().catch((e) => toast(e.message, true));
  live({ schedules: load, devices: () => loadDevices().catch(() => {}) }, load);
  load();
})();
