"use strict";

// All URLs are relative: Home Assistant Ingress serves this page below a prefix.
const $ = (id) => document.getElementById(id);
const selected = new Set();
const altChoice = new Map(); // device id -> "app|channel"
let state = null;
let settingsLoaded = false;
const nameDraft = new Map(); // device id -> name being typed
const profileDraft = new Map(); // device id -> selected profile

function displayName(d) {
  return (d.config && d.config.name) || d.name || d.id;
}

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v === true) e.setAttribute(k, "");
    else if (v !== false && v != null) e.setAttribute(k, v);
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    e.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return e;
}

async function api(path, body) {
  const opts = body === undefined ? {} : {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  };
  const res = await fetch("api/" + path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.status + " " + res.statusText);
  return data;
}

function ago(t) {
  if (!t || t.startsWith("0001")) return "never";
  const s = Math.round((Date.now() - new Date(t)) / 1000);
  if (s < 60) return s + " s ago";
  if (s < 3600) return Math.round(s / 60) + " min ago";
  return Math.round(s / 3600) + " h ago";
}

function mb(bytes) {
  return (bytes / 1048576).toFixed(1) + " MB";
}

function kind(desc, app) {
  if (/matter/i.test(desc)) return "Matter";
  if (/zigbee/i.test(desc)) return "Zigbee";
  return app;
}

function isRunning(job) {
  return job && job.state !== "done" && job.state !== "failed";
}

// ----- rendering -----

function render() {
  const s = state;
  const parts = [];
  parts.push(s.scanning ? "Scanning…" : "Last scan: " + ago(s.last_scan));
  parts.push(s.refreshing ? "Checking firmware…" : "Firmware checked: " + ago(s.last_refresh));
  parts.push(s.devices.length + " device(s)");
  $("status").textContent = parts.join(" · ");
  $("btn-scan").disabled = s.scanning;
  $("btn-refresh").disabled = s.refreshing;

  const errs = s.errors || [];
  $("errors").hidden = errs.length === 0;
  $("errors").textContent = errs.join("\n");

  const ids = new Set(s.devices.map((d) => d.id));
  for (const id of [...selected]) if (!ids.has(id)) selected.delete(id);

  const tbody = $("devices");
  tbody.replaceChildren(...s.devices.map(renderRow));
  $("empty").hidden = s.devices.length > 0;
  $("sel-all").checked = s.devices.length > 0 && selected.size === s.devices.length;
  $("sel-count").textContent = selected.size + " selected";
  $("btn-bulk-stable").disabled = selected.size === 0;
  $("btn-bulk-beta").disabled = selected.size === 0;

  renderConfig();

  const host = s.settings.advertise_host || "<own IP>";
  $("fw-url").textContent = "http://" + host + ":" + s.file_port + "/fw/…";
  $("cache-info").textContent = s.cache_files + " file(s), " + mb(s.cache_bytes);
  $("btn-purge").disabled = s.cache_files === 0;

  if (!settingsLoaded) {
    const f = $("settings");
    f.subnets.value = (s.settings.subnets || []).join("\n");
    f.mdns.checked = !!s.settings.mdns;
    f.advertise_host.value = s.settings.advertise_host || "";
    f.update_method.value = s.settings.update_method || "upload";
    showURLSettings();
    const site = s.settings.site || {};
    $("site").ntp_server.value = site.ntp_server || "";
    $("site").bluetooth.value = site.bluetooth || "";
    settingsLoaded = true;
  }
}

function renderRow(d) {
  const running = isRunning(d.job);
  const offers = d.offers || [];
  const own = (ch) => offers.find((o) => !o.switch && o.channel === ch);
  const alts = offers.filter((o) => o.switch);

  const check = el("input", {
    type: "checkbox", "aria-label": "Select " + d.id,
    onchange: (e) => { e.target.checked ? selected.add(d.id) : selected.delete(d.id); render(); },
  });
  check.checked = selected.has(d.id);

  const device = deviceCell(d);

  const installed = el("td", {},
    el("div", { class: "ver" }, d.ver),
    el("div", {}, el("span", { class: "tag", title: d.app }, kind(d.desc, d.app)),
      kind(d.desc, d.app) !== d.app ? [" ", el("span", { class: "muted" }, d.app)] : null));

  const altCell = el("td", {});
  if (alts.length) {
    const key = (o) => o.app + "|" + o.channel;
    let cur = altChoice.get(d.id);
    if (!alts.some((o) => key(o) === cur)) cur = key(alts[0]);
    const sel = el("select", {
      "aria-label": "Other firmware",
      onchange: (e) => altChoice.set(d.id, e.target.value),
    }, alts.map((o) => {
      const opt = el("option", { value: key(o) }, kind(o.desc, o.app) + " " + o.channel + " " + o.version);
      opt.selected = key(o) === cur;
      return opt;
    }));
    const btn = el("button", {
      type: "button", class: "small", disabled: running || !d.online,
      onclick: () => {
        const [app, channel] = sel.value.split("|");
        const o = alts.find((x) => x.app === app && x.channel === channel);
        confirmSwitch(d, o);
      },
    }, "Switch…");
    altCell.append(el("div", { class: "cell-stack" }, sel, btn));
  } else {
    altCell.append(el("span", { class: "muted" }, "—"));
  }

  return el("tr", { class: d.online ? "" : "offline" },
    el("td", {}, check),
    device,
    installed,
    channelCell(d, own("stable"), running),
    channelCell(d, own("beta"), running),
    altCell,
    el("td", {}, jobCell(d.job)));
}

function deviceCell(d) {
  return el("td", {},
    el("div", {}, el("strong", {}, displayName(d))),
    el("div", { class: "muted" }, d.model + " · Gen" + d.gen),
    el("div", { class: "muted" }, d.host, d.online ? "" : " · offline"));
}

// ----- configuration tab -----

function renderConfig() {
  const s = state;
  $("cfg-devices").replaceChildren(...s.devices.map(renderConfigRow));
  $("cfg-sel-all").checked = s.devices.length > 0 && selected.size === s.devices.length;
  $("cfg-sel-count").textContent = selected.size + " selected";
  $("btn-apply-selected").disabled = selected.size === 0;
  $("btn-apply-drift").disabled = !s.devices.some((d) => d.online && (d.drift || []).length);
}

function renderConfigRow(d) {
  const cfg = d.config;
  const busy = isRunning(d.job) || !d.online;
  const check = el("input", {
    type: "checkbox", "aria-label": "Select " + d.id,
    onchange: (e) => { e.target.checked ? selected.add(d.id) : selected.delete(d.id); render(); },
  });
  check.checked = selected.has(d.id);

  if (!cfg) {
    return el("tr", { class: d.online ? "" : "offline" },
      el("td", {}, check), deviceCell(d),
      el("td", { colspan: "6", class: "muted" }, d.config_error ? "Cannot read config: " + d.config_error : "Config not read yet. Click “Scan for devices”."));
  }

  // Name
  const input = el("input", { "aria-label": "Name", maxlength: "64", spellcheck: "false", placeholder: "(no name)" });
  input.value = nameDraft.has(d.id) ? nameDraft.get(d.id) : cfg.name;
  input.addEventListener("input", () => nameDraft.set(d.id, input.value));
  const saveName = el("button", {
    type: "button", class: "small", disabled: busy,
    onclick: () => action("device/name", { id: d.id, name: input.value }, () => nameDraft.delete(d.id)),
  }, "Save");
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") saveName.click(); });
  const nameCell = el("td", {}, el("div", { class: "inline" }, input, saveName));

  // Mode
  let modeCell;
  if ((cfg.profiles || []).length) {
    const cur = profileDraft.get(d.id) || cfg.profile;
    const sel = el("select", { "aria-label": "Mode", onchange: (e) => profileDraft.set(d.id, e.target.value) },
      cfg.profiles.map((p) => {
        const o = el("option", { value: p }, p);
        o.selected = p === cur;
        return o;
      }));
    const btn = el("button", {
      type: "button", class: "small", disabled: busy,
      onclick: () => confirmProfile(d, sel.value),
    }, "Set…");
    modeCell = el("td", {}, el("div", { class: "inline" }, sel, btn));
  } else {
    modeCell = el("td", { class: "muted" }, "—");
  }

  // NTP + Bluetooth
  const ntp = el("td", { class: "ver" }, cfg.ntp || "(none)");
  const bt = [];
  if (cfg.ble_enable !== undefined) bt.push("Radio " + (cfg.ble_enable ? "on" : "off"));
  if (cfg.ble_rpc !== undefined) bt.push("RPC " + (cfg.ble_rpc ? "on" : "off"));
  const btCell = el("td", {}, bt.length ? bt.join(", ") : el("span", { class: "muted" }, "—"));

  // Site drift
  const drift = d.drift || [];
  const siteCell = el("td", {}, drift.length
    ? el("div", { class: "cell-stack" },
      drift.map((x) => el("span", { class: "drift" }, x)),
      el("button", { type: "button", class: "small primary", disabled: busy, onclick: () => applySite([d.id]) }, "Apply"))
    : el("span", { class: "ok" }, "OK"));

  // Restart
  const restartCell = el("td", {}, cfg.restart_required
    ? el("div", { class: "cell-stack" },
      el("span", { class: "drift" }, "restart needed"),
      el("button", { type: "button", class: "small", disabled: busy, onclick: () => confirmReboot(d) }, "Restart…"))
    : el("span", { class: "muted" }, "—"));

  return el("tr", { class: d.online ? "" : "offline" },
    el("td", {}, check), deviceCell(d), nameCell, modeCell, ntp, btCell, siteCell, restartCell);
}

async function action(path, body, onOK) {
  try {
    await api(path, body);
    if (onOK) onOK();
  } catch (e) {
    alert(e.message);
  }
  poll();
}

async function applySite(ids) {
  try {
    const res = await api("site/apply", { devices: ids });
    const errs = Object.entries(res.errors || {});
    if (errs.length) alert("Not applied:\n" + errs.map(([id, e]) => id + ": " + e).join("\n"));
  } catch (e) {
    alert(e.message);
  }
  poll();
}

async function confirmProfile(d, profile) {
  if (profile === d.config.profile) return;
  const ok = await ask("Change mode to " + profile + "?", [
    el("p", {}, displayName(d) + ": " + d.config.profile + " → " + profile),
    el("p", { class: "warning" }, "The device changes its components (for example cover ↔ 2 switches). " +
      "Settings of the old components and automations that use them may stop working. The device may need a restart."),
  ], "Change mode");
  if (ok) await action("device/profile", { id: d.id, profile }, () => profileDraft.delete(d.id));
}

async function confirmReboot(d) {
  const ok = await ask("Restart " + displayName(d) + "?", [el("p", {}, "The device is offline for a few seconds.")], "Restart");
  if (ok) await action("device/reboot", { id: d.id });
}

function channelCell(d, o, running) {
  if (!o) return el("td", { class: "muted" }, "—");
  const label = el("span", { class: "ver" + (o.newer ? " newer" : "") }, o.version);
  let action = null;
  if (o.same) {
    action = el("span", { class: "muted" }, "installed");
  } else {
    action = el("button", {
      type: "button", class: "small" + (o.newer ? " primary" : ""),
      disabled: running || !d.online,
      onclick: () => confirmUpdate([d], o.channel),
    }, o.newer ? "Update" : "Install");
  }
  return el("td", {}, el("div", { class: "cell-stack" },
    label, o.cached ? null : el("span", { class: "muted" }, "not downloaded yet"), action));
}

function jobCell(job) {
  if (!job) return el("span", { class: "muted" }, "—");
  const cls = job.state === "done" ? "state-done" : job.state === "failed" ? "state-failed" : "state-running";
  return el("div", { class: "cell-stack" },
    el("span", { class: cls }, job.state + " → " + job.version +
      (job.state === "uploading" ? " (" + job.progress + " %)" : "")),
    job.state === "uploading" ? el("progress", { max: "100", value: String(job.progress) }) : null,
    job.message ? el("span", { class: "muted" }, job.message) : null,
    el("span", { class: "muted" }, ago(job.updated)));
}

// ----- actions -----

function ask(title, body, okLabel) {
  $("confirm-title").textContent = title;
  $("confirm-body").replaceChildren(...body);
  $("confirm-ok").textContent = okLabel;
  const dlg = $("confirm");
  dlg.returnValue = "cancel";
  dlg.showModal();
  return new Promise((resolve) => {
    dlg.addEventListener("close", () => resolve(dlg.returnValue === "ok"), { once: true });
  });
}

async function confirmUpdate(devices, channel) {
  const lines = devices.map((d) => {
    const o = (d.offers || []).find((x) => !x.switch && x.channel === channel);
    return el("li", {}, displayName(d) + ": " + d.ver + " → " + (o ? o.version : "?"));
  });
  const ok = await ask(
    "Install " + channel + " firmware?",
    [el("p", {}, "The devices get the firmware from this add-on, install it and reboot."), el("ul", {}, lines)],
    "Install");
  if (ok) await startUpdate(devices.map((d) => d.id), channel, "");
}

async function confirmSwitch(d, o) {
  const ok = await ask(
    "Switch to " + kind(o.desc, o.app) + " firmware?",
    [
      el("p", {}, displayName(d) + ": " + d.app + " " + d.ver + " → " + o.app + " " + o.version + " (" + o.channel + ")"),
      el("p", { class: "warning" },
        "This installs a different firmware (" + o.desc + "). Settings and pairings of the current firmware may be lost. " +
        "You must pair the device again in the new ecosystem."),
    ],
    "Switch firmware");
  if (ok) await startUpdate([d.id], o.channel, o.app);
}

async function startUpdate(devices, channel, app) {
  try {
    const res = await api("update", { devices, channel, app });
    const errs = Object.entries(res.errors || {});
    if (errs.length) alert("Not started:\n" + errs.map(([id, e]) => id + ": " + e).join("\n"));
  } catch (e) {
    alert("Update failed: " + e.message);
  }
  poll();
}

async function bulk(channel) {
  const devs = state.devices.filter((d) => selected.has(d.id));
  await confirmUpdate(devs, channel);
}

// ----- wiring -----

async function poll() {
  try {
    state = await api("state");
    // Do not rebuild while a dropdown is open or a name is typed: it would reset it.
    const a = document.activeElement;
    if (a && (a.tagName === "SELECT" || (a.tagName === "INPUT" && a.type !== "checkbox" && a.closest("table")))) return;
    render();
  } catch (e) {
    $("errors").hidden = false;
    $("errors").textContent = "Cannot reach the add-on: " + e.message;
  }
}

$("btn-scan").addEventListener("click", async () => { await api("scan", {}); poll(); });
$("btn-refresh").addEventListener("click", async () => { await api("refresh", {}); poll(); });
$("btn-purge").addEventListener("click", async () => {
  const ok = await ask("Delete cached firmware?", [
    el("p", {}, "All " + state.cache_files + " ZIP file(s) (" + mb(state.cache_bytes) + ") are deleted."),
    el("p", {}, "The next firmware check downloads the offered versions again. " +
      "Older versions cannot be downloaded again: Shelly only offers the newest stable and beta."),
  ], "Delete");
  if (!ok) return;
  try {
    const r = await api("cache/purge", {});
    $("purge-msg").textContent = "Deleted " + r.files + " file(s), " + mb(r.bytes) + ".";
  } catch (e) {
    $("purge-msg").textContent = "Not deleted: " + e.message;
  }
  poll();
});
$("btn-bulk-stable").addEventListener("click", () => bulk("stable"));
$("btn-bulk-beta").addEventListener("click", () => bulk("beta"));
$("sel-all").addEventListener("change", (e) => {
  for (const d of state.devices) e.target.checked ? selected.add(d.id) : selected.delete(d.id);
  render();
});
// Both forms are saved together: the API takes the whole settings object.
async function saveSettings(msgId, okText) {
  const f = $("settings");
  const site = $("site");
  const body = {
    subnets: f.subnets.value.split(/[\n,]/).map((x) => x.trim()).filter(Boolean),
    mdns: f.mdns.checked,
    advertise_host: f.advertise_host.value.trim(),
    update_method: f.update_method.value,
    site: { ntp_server: site.ntp_server.value.trim(), bluetooth: site.bluetooth.value },
  };
  try {
    await api("settings", body);
    $(msgId).textContent = okText;
  } catch (err) {
    $(msgId).textContent = "Error: " + err.message;
  }
  poll();
}
$("settings").addEventListener("submit", (e) => {
  e.preventDefault();
  saveSettings("settings-msg", "Saved. Click “Scan for devices” to use the new subnets.");
});
$("site").addEventListener("submit", (e) => {
  e.preventDefault();
  saveSettings("site-msg", "Saved. Devices that differ are now marked. Click Apply to change them.");
});
$("cfg-sel-all").addEventListener("change", (e) => {
  for (const d of state.devices) e.target.checked ? selected.add(d.id) : selected.delete(d.id);
  render();
});
$("btn-apply-selected").addEventListener("click", () => applySite([...selected]));
$("btn-apply-drift").addEventListener("click", () =>
  applySite(state.devices.filter((d) => d.online && (d.drift || []).length).map((d) => d.id)));
for (const b of document.querySelectorAll(".tabs button")) {
  b.addEventListener("click", () => {
    for (const x of document.querySelectorAll(".tabs button")) x.classList.toggle("active", x === b);
    $("tab-firmware").hidden = b.dataset.tab !== "firmware";
    $("tab-config").hidden = b.dataset.tab !== "config";
  });
}

function showURLSettings() {
  $("url-settings").hidden = $("settings").update_method.value !== "url";
}
$("settings").update_method.addEventListener("change", showURLSettings);

poll();
setInterval(poll, 2000);
