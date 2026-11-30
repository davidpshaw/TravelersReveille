// common.js: helpers shared by every reveille page.
//
// Plain browser JavaScript with no libraries. Every page script runs after
// this file and uses the functions on the global `lw` object. User data is
// always inserted as text (never as HTML), so a device name can't inject markup.
'use strict';

const lw = (() => {
  /**
   * Calls the reveille JSON API.
   *
   * @param {string} method - HTTP method, e.g. "GET" or "PATCH".
   * @param {string} path - API path, e.g. "/api/devices".
   * @param {object} [body] - Optional request body, sent as JSON.
   * @returns {Promise<any>} The parsed JSON response, or null for 204 No Content.
   * @throws {Error} With the server's error message if the request fails.
   */
  async function api(method, path, body) {
    const opts = { method, headers: {} };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    const res = await fetch(path, opts);
    if (res.status === 401) {
      location.href = '/login?next=' + encodeURIComponent(location.pathname + location.search);
      throw new Error('login required');
    }
    if (res.status === 204) return null;
    let data = null;
    try { data = await res.json(); } catch (e) { /* non-JSON error page */ }
    if (!res.ok) throw new Error((data && data.error) || res.statusText);
    return data;
  }

  /**
   * Creates a DOM element. Children that are strings become text nodes,
   * which keeps user data from being read as HTML.
   *
   * @param {string} tag - The element name, e.g. "td".
   * @param {object} [attrs] - Attributes to set; "class" sets className,
   *   "dataset" sets data-* values, and keys starting with "on" add event listeners.
   * @param {...(Node|string|number|null)} children - Contents; null is skipped.
   * @returns {HTMLElement} The new element.
   */
  function el(tag, attrs, ...children) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v === null || v === undefined || v === false) continue;
      if (k === 'class') node.className = v;
      else if (k === 'dataset') Object.assign(node.dataset, v);
      else if (k.startsWith('on')) node.addEventListener(k.slice(2), v);
      else if (v === true) node.setAttribute(k, '');
      else node.setAttribute(k, v);
    }
    for (const c of children.flat()) {
      if (c === null || c === undefined || c === false) continue;
      node.append(c instanceof Node ? c : document.createTextNode(String(c)));
    }
    return node;
  }

  /**
   * Replaces all children of an element.
   *
   * @param {HTMLElement} parent - The element to fill.
   * @param {...(Node|string)} children - The new contents.
   * @returns {void}
   */
  function fill(parent, ...children) {
    parent.replaceChildren(...children.flat().filter((c) => c !== null && c !== undefined));
  }

  /**
   * Makes a one-row table message such as "No schedules yet".
   *
   * @param {number} cols - How many columns the row should span.
   * @param {string} text - The message.
   * @returns {HTMLTableRowElement} The row.
   */
  function emptyRow(cols, text) {
    return el('tr', null, el('td', { colspan: cols, class: 'muted' }, text));
  }

  /**
   * Tells whether an API timestamp is unset (Go sends the zero time as year 1).
   *
   * @param {string} iso - The timestamp.
   * @returns {boolean} True if there is no real time.
   */
  function isZero(iso) {
    return !iso || iso.startsWith('0001-');
  }

  /**
   * Formats a timestamp relative to now, e.g. "5 min ago" or "in 2 h".
   *
   * @param {string} iso - An ISO 8601 timestamp from the API.
   * @returns {string} The relative time, or "never" for an unset time.
   */
  function ago(iso) {
    if (isZero(iso)) return 'never';
    const secs = Math.round((Date.now() - new Date(iso).getTime()) / 1000);
    const abs = Math.abs(secs);
    let text;
    if (abs < 45) text = 'just now';
    else if (abs < 3600) text = Math.round(abs / 60) + ' min';
    else if (abs < 86400) text = Math.round(abs / 3600) + ' h';
    else text = Math.round(abs / 86400) + ' d';
    if (text === 'just now') return text;
    return secs >= 0 ? text + ' ago' : 'in ' + text;
  }

  /**
   * Formats a timestamp as a local date and time.
   *
   * @param {string} iso - An ISO 8601 timestamp from the API.
   * @param {string} [timeZone] - An IANA zone to show it in (default: the browser's).
   * @returns {string} e.g. "Mon, Dec 1, 6:30 AM", or "—" for an unset time.
   */
  function when(iso, timeZone) {
    if (isZero(iso)) return '—';
    return new Date(iso).toLocaleString(undefined, {
      weekday: 'short', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', timeZone,
    });
  }

  let toastTimer = null;

  /**
   * Shows a short message at the bottom of the page for a few seconds.
   *
   * @param {string} msg - The message.
   * @param {boolean} [isError] - True to show it in the error colour.
   * @returns {void}
   */
  function toast(msg, isError) {
    const t = document.getElementById('toast');
    t.textContent = msg;
    t.classList.toggle('error', !!isError);
    t.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { t.hidden = true; }, isError ? 6000 : 3000);
  }

  /**
   * Runs an async action from a button, disabling the button while it runs
   * and showing any error as a toast.
   *
   * @param {HTMLButtonElement} button - The button that was pressed.
   * @param {function(): Promise<any>} action - The work to do.
   * @returns {Promise<void>}
   */
  async function busy(button, action) {
    button.disabled = true;
    try {
      await action();
    } catch (e) {
      toast(e.message, true);
    } finally {
      button.disabled = false;
    }
  }

  /**
   * Waits until calls stop for `ms` milliseconds, then calls fn once.
   *
   * @param {Function} fn - The function to call.
   * @param {number} ms - The quiet period.
   * @returns {Function} The debounced function.
   */
  function debounce(fn, ms) {
    let t = null;
    return (...args) => {
      clearTimeout(t);
      t = setTimeout(() => fn(...args), ms);
    };
  }

  /**
   * Connects to the live-update stream and calls a handler for each event.
   * The browser's EventSource reconnects by itself; while it is down, the
   * page refreshes every 30 seconds instead. The top-bar dot shows which.
   *
   * @param {Object<string, function(any): void>} handlers - Called by event
   *   type ("devices", "scan", "wake", "schedules") with the event's data.
   * @param {function(): void} refresh - Reloads the page's data; called on
   *   reconnect (to catch up on missed events) and by the fallback timer.
   * @returns {void}
   */
  function live(handlers, refresh) {
    const dot = document.getElementById('live');
    let poll = null;
    let wasOpen = false;
    const startPolling = () => { if (!poll) poll = setInterval(refresh, 30000); };
    const stopPolling = () => { clearInterval(poll); poll = null; };

    const es = new EventSource('/api/events');
    es.onopen = () => {
      dot.classList.add('on');
      dot.textContent = 'live';
      stopPolling();
      if (wasOpen) refresh();
      wasOpen = true;
    };
    es.onerror = () => {
      dot.classList.remove('on');
      dot.textContent = 'reconnecting';
      startPolling();
    };
    for (const [type, fn] of Object.entries(handlers)) {
      es.addEventListener(type, (ev) => {
        let data = null;
        try { data = JSON.parse(ev.data); } catch (e) { /* ignore bad event */ }
        fn(data);
      });
    }
    startPolling(); // until the first connection opens
  }

  /**
   * Fills a <select> with every time zone the browser knows, with one
   * pre-selected.
   *
   * @param {HTMLSelectElement} select - The select to fill.
   * @param {string} selected - The zone to select, e.g. "America/New_York".
   * @returns {void}
   */
  function timeZones(select, selected) {
    let zones = [];
    try { zones = Intl.supportedValuesOf('timeZone'); } catch (e) { zones = []; }
    if (!zones.includes('UTC')) zones.unshift('UTC');
    if (selected && !zones.includes(selected)) zones.unshift(selected);
    fill(select, zones.map((z) => el('option', { value: z, selected: z === selected }, z.replaceAll('_', ' '))));
  }

  /**
   * Shows the next run times of a cron expression under a form as it is
   * typed, or the reason it is invalid.
   *
   * @param {HTMLInputElement} input - The cron expression field.
   * @param {HTMLSelectElement} tzSelect - The time zone select.
   * @param {HTMLElement} out - Where to show the preview.
   * @returns {void}
   */
  function cronPreview(input, tzSelect, out) {
    const help = Array.from(out.childNodes, (n) => n.cloneNode(true));
    const update = debounce(async () => {
      const expr = input.value.trim();
      if (!expr) { fill(out, help.map((n) => n.cloneNode(true))); return; }
      try {
        const q = new URLSearchParams({ expr, tz: tzSelect.value });
        const res = await api('GET', '/api/cron/preview?' + q);
        if (res.error) {
          fill(out, el('span', { class: 'error' }, res.error));
        } else {
          fill(out, 'Next runs: ', res.runs.slice(0, 3).map((r) => when(r, tzSelect.value)).join(' · '));
        }
      } catch (e) {
        fill(out, el('span', { class: 'error' }, e.message));
      }
    }, 300);
    input.addEventListener('input', update);
    tzSelect.addEventListener('change', update);
  }

  /**
   * Turns a button into a two-step "are you sure?" button: the first click
   * changes its label, the second (within 4 seconds) runs the action.
   * This avoids browser confirm() pop-ups.
   *
   * @param {HTMLButtonElement} button - The button.
   * @param {string} confirmLabel - The label shown after the first click.
   * @param {function(): Promise<any>} action - Runs on the second click.
   * @returns {void}
   */
  function confirmButton(button, confirmLabel, action) {
    const label = button.textContent;
    let armed = null;
    button.addEventListener('click', () => {
      if (!armed) {
        button.textContent = confirmLabel;
        button.classList.add('confirm');
        armed = setTimeout(() => { button.textContent = label; button.classList.remove('confirm'); armed = null; }, 4000);
        return;
      }
      clearTimeout(armed);
      armed = null;
      button.textContent = label;
      button.classList.remove('confirm');
      busy(button, action);
    });
  }

  /**
   * Describes a scan status for display.
   *
   * @param {object} st - The status from /api/scan.
   * @returns {string} e.g. "Scanning…" or "Last scan 3 min ago · 24 devices".
   */
  function scanText(st) {
    if (st.running) return 'Scanning…';
    if (isZero(st.last_end)) return 'No scan yet';
    let t = 'Last scan ' + ago(st.last_end) + ' · ' + st.last_found + ' devices';
    if (st.last_error) t += ' · problem: ' + st.last_error;
    return t;
  }

  return { api, el, fill, emptyRow, isZero, ago, when, toast, busy, debounce, live, timeZones, cronPreview, confirmButton, scanText };
})();
