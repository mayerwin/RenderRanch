"use strict";

// RenderRanch: the page polls /api/state every second and
// updates in place (forms being filled in are never redrawn).

const $ = (sel, el = document) => el.querySelector(sel);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const REPO = "https://github.com/mayerwin/RenderRanch";
let S = null;          // last state
let build = null;      // the app build this page was loaded from
let shownRole = null;  // role whose layout is on screen
const jobEls = {};     // job id -> element

async function api(path, body) {
  const opt = body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) };
  const r = await fetch(path, opt);
  let data = null;
  try { data = await r.json(); } catch (e) { /* empty */ }
  if (!r.ok) throw new Error((data && data.error) || ("HTTP " + r.status));
  return data;
}

function toast(msg) {
  const t = document.createElement("div");
  t.className = "toast";
  t.textContent = msg;
  document.body.appendChild(t);
  setTimeout(() => t.remove(), 6000);
}

async function act(fn) {
  try { await fn(); } catch (e) { toast(e.message); }
  poll();
}

// ------------------------------------------------------------------ polling
let polling = false;
async function poll() {
  if (polling) return;
  polling = true;
  try {
    S = await api("/api/state");
    // A page left open from an older version of the app reloads itself.
    if (build && S.build && S.build !== build) { location.reload(); return; }
    build = build || S.build;
    render();
    if (location.hash === "#settings" && !drawerOpen) { history.replaceState(null, "", location.pathname); openDrawer(); }
  } catch (e) {
    $("#main").innerHTML = `<div class="banner error"><b>The app is not running.</b><br>Open RenderRanch again to continue.</div>`;
    shownRole = null;
  } finally {
    polling = false;
  }
}
setInterval(poll, 1000);
poll();

function render() {
  renderTop();
  if (S.role !== shownRole) {
    shownRole = S.role;
    for (const k in jobEls) delete jobEls[k];
    if (!S.role) layoutChoose();
    else if (S.role === "server") layoutServer();
    else layoutWorker();
  }
  if (S.role === "server") renderServer();
  if (S.role === "worker") renderWorker();
  renderDrawer();
  renderFoot();
}

// The data folder's size (asked now and then: walking it takes a moment).
let usage = null, usageAt = 0;
async function refreshUsage(force) {
  if (!force && Date.now() - usageAt < 60000) return;
  usageAt = Date.now();
  try { usage = await api("/api/data-usage"); } catch (e) { /* not important */ }
  if (S) { renderFoot(); renderDrawer(); }
}
function gb(n) {
  if (!n) return "0 MB";
  return n >= 1e9 ? (n / 1e9).toFixed(1) + " GB" : Math.max(1, Math.round(n / 1e6)) + " MB";
}

const ICON_GH = `<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path fill="currentColor" d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.013 8.013 0 0016 8c0-4.42-3.58-8-8-8z"/></svg>`;

// The footer: the version, the data folder (so nobody wonders where the
// downloads went), help and the project's page.
function renderFoot() {
  refreshUsage(false);
  const html = `<span class="foot-ver">RenderRanch ${esc(S.version)} · ${esc(S.os)}</span>
    <a href="#" id="lnkData" title="${esc(S.data_dir || "")}">Data folder${usage ? ` · ${gb(usage.total)}` : ""}</a>
    <span class="grow"></span>
    <a href="${REPO}/issues" target="_blank" rel="noopener">Report a problem</a>
    <a class="ghlink" href="${REPO}" target="_blank" rel="noopener" title="Source code, help and new versions">${ICON_GH}<span>GitHub</span></a>`;
  setHTML($("#foot"), html, () => {
    $("#lnkData").onclick = (e) => { e.preventDefault(); openDrawer("dStorage"); };
  });
}

const ICON_GEAR = `<svg viewBox="0 0 24 24" width="19" height="19" aria-hidden="true"><path fill="none" stroke="currentColor" stroke-width="1.8" d="M12 15.2a3.2 3.2 0 1 0 0-6.4 3.2 3.2 0 0 0 0 6.4Z"/><path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" d="m19.4 13.5.1-1.5-.1-1.5 2-1.6-2-3.4-2.4 1a7.6 7.6 0 0 0-2.6-1.5L14 2.5h-4l-.4 2.5A7.6 7.6 0 0 0 7 6.5l-2.4-1-2 3.4 2 1.6-.1 1.5.1 1.5-2 1.6 2 3.4 2.4-1a7.6 7.6 0 0 0 2.6 1.5l.4 2.5h4l.4-2.5a7.6 7.6 0 0 0 2.6-1.5l2.4 1 2-3.4-2-1.6Z"/></svg>`;

// The header: who this computer is and how it is doing, the update notice
// when there is one, and the settings.
function renderTop() {
  const role = S.role;
  let mid = "";
  if (role) {
    let lamp = "", what = "";
    if (role === "server" && S.server) {
      const jobs = S.server.jobs || [];
      const busy = jobs.some((j) => j.status === "rendering");
      const n = (S.server.workers || []).length;
      lamp = S.server.state === "error" ? "warn" : busy ? "busy" : S.server.state === "starting" ? "warn" : "";
      what = S.server.state === "starting" ? "getting ready" : busy ? "rendering" : `${n} computer${n === 1 ? "" : "s"}`;
    } else if (role === "worker" && S.worker) {
      const l = S.worker.level;
      lamp = l === "rendering" ? "busy" : l === "ready" ? "" : l === "paused" ? "off" : "warn";
      what = (heroTitles[l] || l || "").toLowerCase();
    }
    mid = `<span class="who ${role}"><span class="lamp ${lamp}"></span><span class="role-tag">${role}</span><span class="host">${esc(S.host)}</span><span class="muted">${esc(what)}</span></span>`;
  }
  setHTML($("#topMid"), mid);
  const u = S.update || {};
  const html = (u.available ? `<button class="upd-pill" id="btnUpdPill" title="A new version is available">↑ Version ${esc(u.latest)}</button>` : "") +
    `<button class="icon-btn" id="btnSettings" aria-label="Settings" title="Settings">${ICON_GEAR}${u.available ? `<span class="badge"></span>` : ""}</button>`;
  setHTML($("#topActions"), html, () => {
    $("#btnSettings").onclick = () => openDrawer();
    const up = $("#btnUpdPill");
    if (up) up.onclick = () => openDrawer("dUpdates");
  });
}

function confirmBusy() {
  const busy = S.server && (S.server.jobs || []).some((j) => j.status === "rendering");
  if (!busy) return true;
  // A plain sentence in the page would be nicer, but this one must interrupt.
  return window.confirm("A render is running. Stop the server anyway? It can resume later from where it stopped.");
}

// ------------------------------------------------------------------ settings drawer
let drawerOpen = false;
function openDrawer(section) {
  drawerOpen = true;
  const d = $("#drawer"), sc = $("#scrim");
  sc.hidden = false;
  requestAnimationFrame(() => { sc.classList.add("on"); d.classList.add("on"); });
  d.setAttribute("aria-hidden", "false");
  refreshUsage(true);
  renderDrawer();
  if (section) $("#" + section).scrollIntoView({ block: "start" });
  d.focus();
}
function closeDrawer() {
  drawerOpen = false;
  const d = $("#drawer"), sc = $("#scrim");
  d.classList.remove("on"); sc.classList.remove("on");
  d.setAttribute("aria-hidden", "true");
  setTimeout(() => { if (!drawerOpen) sc.hidden = true; }, 250);
}
$("#drawerClose").onclick = closeDrawer;
$("#scrim").onclick = closeDrawer;
document.addEventListener("keydown", (e) => { if (e.key === "Escape" && drawerOpen) closeDrawer(); });
$("#btnLog").onclick = () => {
  const l = $("#logBox");
  l.hidden = !l.hidden;
  $("#btnLog").textContent = l.hidden ? "Show" : "Hide";
  renderDrawer();
  if (!l.hidden) l.scrollTop = l.scrollHeight;
};

function drow(title, desc, control) {
  return `<div class="drow"><div class="dtxt"><b>${title}</b>${desc ? `<span>${desc}</span>` : ""}</div>${control}</div>`;
}
function dtoggle(id, on) {
  return `<label class="toggle"><input type="checkbox" id="${id}" ${on ? "checked" : ""}><i></i></label>`;
}

function renderDrawer() {
  if (!S || !drawerOpen) return;
  const st = S.settings, u = S.update || {};
  const roleName = S.role === "server" ? "Server" : S.role === "worker" ? "Worker" : "Not chosen yet";
  // This computer
  setHTML($("#dComputer"), `<h3>This computer</h3>
    ${drow(esc(S.host), `${esc(roleName)}${S.service ? " · Linux service" : ""}`,
      S.service ? "" : S.role ? `<button class="btn small" id="dRole">Change role</button>` : "")}
    ${S.service ? "" : drow("Start in this role next time", "Skip the first question when the app opens.", dtoggle("dRemember", st.remember_role))}
    ${S.service ? "" : drow("Quit RenderRanch", "Stops the app on this computer. Renders resume where they stopped.", `<button class="btn small danger" id="dQuit">Quit</button>`)}`, () => {
    const r = $("#dRole");
    if (r) r.onclick = () => { if (confirmBusy()) { closeDrawer(); act(() => api("/api/role", { role: "", remember: false })); } };
    const rm = $("#dRemember");
    if (rm) rm.onchange = (e) => act(() => api("/api/settings", { remember_role: e.target.checked }));
    const q = $("#dQuit");
    if (q) q.onclick = () => {
      if (!confirmBusy()) return;
      closeDrawer();
      api("/api/quit", {}).catch(() => {});
      setTimeout(() => { $("#main").innerHTML = `<div class="banner info"><b>Stopped.</b> You can close this tab.</div>`; }, 400);
    };
  });
  // Updates
  const checked = u.checked && !u.checked.startsWith("0001") ? "Checked " + new Date(u.checked).toLocaleString() : "Not checked yet";
  let state;
  if (u.installing) state = `<div class="upd-state avail"><b>${esc(u.status || "Installing the update…")}</b><span class="spinner"></span></div>`;
  else if (u.available) state = `<div class="upd-state avail"><span><b>Version ${esc(u.latest)} is available.</b>${u.waiting ? " It installs when this render is done." : ""}</span>
      ${u.can_install ? `<button class="btn small primary" id="dInstall">Install now</button>` : `<a class="btn small" href="${esc(u.url)}" target="_blank" rel="noopener">Download it</a>`}</div>`;
  else state = `<div class="upd-state"><span>${u.error ? esc("Could not check: " + u.error) : "You have the latest version."} <span class="muted small">${esc(checked)}</span></span>
      <button class="btn small" id="dCheck">Check now</button></div>`;
  setHTML($("#dUpdates"), `<h3>Updates</h3>
    <div class="ver">${esc(S.version)}<small>${esc(S.os)}</small></div>
    ${state}
    ${drow("Look for new versions", "Only while the app is open: nothing is scheduled on this computer.",
      `<select id="dPeriod">${["daily", "weekly", "monthly", "never"].map((x) => `<option value="${x}" ${st.update_check === x ? "selected" : ""}>${x[0].toUpperCase() + x.slice(1)}</option>`).join("")}</select>`)}
    ${drow("Install them by itself", S.role === "worker" ? "A worker always installs its server's version, so the farm runs one version." : "Never during a render.", dtoggle("dAuto", st.auto_update))}`, () => {
    $("#dPeriod").onchange = (e) => act(() => api("/api/settings", { update_check: e.target.value }));
    $("#dAuto").onchange = (e) => act(() => api("/api/settings", { auto_update: e.target.checked }));
    const c = $("#dCheck");
    if (c) c.onclick = () => act(async () => { const r = await api("/api/check-updates", {}); toast(r.error ? "Could not check: " + r.error : r.available ? "Version " + r.latest + " is available." : "You have the latest version."); });
    const i = $("#dInstall");
    if (i) i.onclick = () => act(async () => { await api("/api/install-update", {}); toast("Installing the new version: the page reloads by itself."); });
  });
  // Storage
  setHTML($("#dStorage"), `<h3>Storage</h3>
    <div class="ver">${usage ? gb(usage.total) : "…"}<small>in the data folder</small></div>
    ${drow("Data folder", `Everything RenderRanch keeps: the Blender copies it downloaded, renders in progress, settings and the farm's identity. To remove RenderRanch completely, delete the app and this folder.<span class="path" style="margin-top:4px">${esc(S.data_dir || "")}</span>`, `<button class="btn small" id="dOpen">Open</button>`)}
    ${drow("Free disk space", `${usage && usage.downloads ? `Frees ${gb(usage.downloads)}: ` : ""}deletes the Blender and Flamenco copies the app downloaded; they come back when needed. Settings and farms are kept.${S.role ? " Available after Change role, while this computer is neither server nor worker." : ""}`,
      `<button class="btn small" id="dClean" ${S.role ? "disabled" : ""}>Free space</button>`)}`, () => {
    $("#dOpen").onclick = () => api("/api/open-data", {});
    $("#dClean").onclick = () => { if (window.confirm("Delete the Blender and Flamenco copies this app downloaded? They are downloaded again when needed.")) act(async () => { await api("/api/cleanup", {}); await refreshUsage(true); toast("Done."); }); };
  });
  setHTML($("#dFoot"), `<span>RenderRanch ${esc(S.version)}</span><span>Esc to close</span>`);
  const lb = $("#logBox");
  if (!lb.hidden) {
    const atEnd = lb.scrollTop + lb.clientHeight >= lb.scrollHeight - 4;
    lb.textContent = (S.log || []).join("\n");
    if (atEnd) lb.scrollTop = lb.scrollHeight;
  }
}

// ------------------------------------------------------------------ choose
function layoutChoose() {
  const main = $("#main");
  main.innerHTML = "";
  main.appendChild($("#tplChoose").content.cloneNode(true));
  $("#remember").checked = !!S.settings.remember_role;
  main.querySelectorAll(".role").forEach((b) => {
    b.onclick = () => act(() => api("/api/role", { role: b.dataset.role, remember: $("#remember").checked }));
  });
}

// ------------------------------------------------------------------ server
function layoutServer() {
  $("#main").innerHTML = `
    <div id="srvBanner"></div>
    <div class="grid2">
      <div>
        <section class="card rise" id="newRender">
          <h2>New render</h2>
          <div class="drop">
            <button class="btn primary big" id="btnPick">Choose a .blend file…</button>
            <div class="hint">It is checked and packed, textures included, so every computer gets everything it needs.</div>
            <div class="pathrow"><input id="pathIn" placeholder="…or paste the path of a .blend file"><button class="btn" id="btnPath">Use</button></div>
          </div>
          <div id="recentBox"></div>
        </section>
        <div id="jobs"></div>
      </div>
      <aside class="side">
        <section class="card rise" id="computers"><h2>Farm <span class="grow"></span><span class="count-chip" id="farmCount"></span></h2><div id="compList"></div></section>
        <section class="card rise" id="farmInfo"></section>
      </aside>
    </div>`;
  $("#btnPick").onclick = () => act(async () => {
    const r = await api("/api/server/pick-file", {});
    if (r.path) await api("/api/server/prepare", { path: r.path });
  });
  const usePath = () => act(async () => {
    const p = $("#pathIn").value.trim();
    if (!p) return;
    await api("/api/server/prepare", { path: p });
    $("#pathIn").value = "";
  });
  $("#btnPath").onclick = usePath;
  $("#pathIn").onkeydown = (e) => { if (e.key === "Enter") usePath(); };
  loadRecent();
}

async function loadRecent() {
  try {
    const list = await api("/api/server/recent");
    const box = $("#recentBox");
    if (!box || !list || !list.length) return;
    box.innerHTML = `<div class="recent-label">Recently opened in Blender</div><div class="recent">` +
      list.map((f, i) => `<button class="chip" data-i="${i}" title="${esc(f.path)}">${esc(f.name)}</button>`).join("") + `</div>`;
    box.querySelectorAll(".chip").forEach((c) => {
      c.onclick = () => act(() => api("/api/server/prepare", { path: list[+c.dataset.i].path }));
    });
  } catch (e) { /* not important */ }
}

function renderServer() {
  const sv = S.server;
  if (!sv) return;
  // banner while starting / on error
  let b = "";
  if (sv.state === "starting") {
    const p = sv.progress || {};
    b = `<div class="banner info"><b>Getting ready…</b> ${esc(sv.message)}
      ${p.active ? `<div style="margin-top:10px" class="bar blue ${p.percent < 0 ? "indet" : ""}"><i style="width:${Math.max(0, p.percent)}%"></i></div>
      <div class="muted small" style="margin-top:4px">${esc(p.label)} ${p.total > 0 ? `${(p.done / 1e6).toFixed(0)} / ${(p.total / 1e6).toFixed(0)} MB` : ""}</div>` : ""}</div>`;
  } else if (sv.state === "error") {
    b = `<div class="banner error"><b>The server could not start.</b><br>${esc(sv.message)}<br><button class="btn small" style="margin-top:10px" id="btnRetrySrv">Try again</button></div>`;
  }
  setHTML($("#srvBanner"), b, () => {
    const r = $("#btnRetrySrv");
    if (r) r.onclick = () => act(async () => { await api("/api/role", { role: "", remember: S.settings.remember_role }); await new Promise((res) => setTimeout(res, 500)); await api("/api/role", { role: "server", remember: S.settings.remember_role }); });
  });
  $("#newRender").style.opacity = sv.state === "ready" ? 1 : 0.5;
  $("#btnPick").disabled = sv.state !== "ready";

  renderComputers(sv);
  renderFarmInfo(sv);
  renderJobs(sv.jobs || []);
}

function setHTML(el, html, after) {
  if (!el || el.dataset.h === html) return;
  el.innerHTML = html;
  el.dataset.h = html;
  if (after) after();
}

function stateWord(w) {
  switch (w.state) {
    case "rendering": return "Rendering";
    case "awake": return "Ready";
    case "asleep": return "Asleep";
    case "paused": return "Not taking part";
    case "preparing": return "Getting ready";
    case "starting": return "Starting";
    case "error": return "Problem";
    case "offline": return "Offline";
  }
  return w.state;
}

function renderComputers(sv) {
  const ws = sv.workers || [];
  const busy = ws.filter((w) => w.state === "rendering").length;
  setHTML($("#farmCount"), ws.length ? `${ws.length} on · ${busy} rendering` : "");
  let html = "";
  for (const w of ws) {
    const prog = w.progress && w.progress.active ? ` · ${esc(w.progress.label)} ${w.progress.percent >= 0 ? Math.round(w.progress.percent) + "%" : ""}` : "";
    html += `<div class="comp"><span class="dot ${esc(w.state)}"></span>
      <div class="info"><div class="name">${esc(w.name)}${w.local ? `<span class="tag me">this computer</span>` : ""}${w.os ? `<span class="tag">${esc(w.os)}</span>` : ""}${w.version && w.version !== S.version ? `<span class="tag" title="It installs this server's version by itself">v${esc(w.version)}</span>` : ""}</div>
      <div class="detail">${esc(stateWord(w))}${w.detail ? " · " + esc(w.detail) : ""}${prog}</div>
      ${w.device ? `<div class="detail">⚙️ ${esc(w.device)}</div>` : ""}${remoteSettings(w)}</div>
      <div class="count">${w.frames_done ? `${w.frames_done}<small>frames</small>` : ""}</div></div>`;
  }
  if (!ws.length) html = `<div class="muted">No computer is connected yet.</div>`;
  html = `<div>${html}</div>`;
  const others = ws.filter((w) => !w.local).length;
  html += `<div class="switch" style="margin-top:8px"><div class="txt"><b>This computer renders too</b><span>Turn off to keep it free while the others work.</span></div>
    <label class="toggle"><input type="checkbox" id="tgLocal" ${S.settings.server_renders ? "checked" : ""}><i></i></label></div>
`;
  const reqs = sv.requests || [];
  const reqHTML = reqs.map((q) => `<div class="request"><span class="who-asks">${esc(q.name)}</span> <span class="muted small">${esc(q.os)} · ${esc(q.addr)}</span><div class="small" style="margin-top:2px">asks to join this farm.</div>
      <div class="row-btns"><button class="btn primary small" data-allow="${esc(q.id)}">Allow</button><button class="btn ghost small" data-refuse="${esc(q.id)}">Refuse</button>
        <span class="small muted">It shows <b class="code">${esc(q.code)}</b> too (optional check).</span></div></div>`).join("");
  const names = reqs.map((q) => q.name.toLowerCase());
  const twins = names.some((n, i) => names.indexOf(n) !== i);
  const pairedNames = (sv.paired || []).filter((p) => !p.local).map((p) => p.name.toLowerCase());
  const known = reqs.filter((q) => pairedNames.includes(q.name.toLowerCase())).map((q) => q.name);
  const warns = [];
  if (twins) warns.push("Two computers ask with the same name: compare the codes, and allow only the one whose code matches.");
  if (known.length) warns.push(`${known.join(", ")} is already in the farm. If it was not reinstalled or reset, this may be another device using its name: compare the codes before you allow it (allowing replaces the old one).`);
  if (reqs.length) for (const x of sv.join_warnings || []) warns.push(`The device at ${x.addr} started ${x.count} join requests without finishing them. Compare the codes before you allow anything.`);
  html = warns.map((t) => `<div class="err" style="margin:0 0 10px">${esc(t)}</div>`).join("") + reqHTML + html;
  if (!others && !reqs.length) {
    html += `<div class="muted small" style="margin-top:10px">To add a computer, open RenderRanch on it and choose <b>Worker</b>: it asks to join this farm, and you click <b>Allow</b> here. A computer you allow renders this farm's files as this one does, scripts included: allow your own computers.
      On Windows, allow the app when the firewall asks (private networks).${(sv.addresses || []).length ? ` This server's address: <b>${esc(sv.addresses[0])}</b>.` : ""}</div>`;
  }
  const paired = (sv.paired || []).filter((p) => !p.local);
  if (paired.length) {
    html += `<details class="adv"><summary>Computers allowed to join (${paired.length})</summary>` +
      paired.map((p) => `<div class="comp small"><div class="info">${esc(p.name)} <span class="muted">${esc(p.os)} · since ${esc(new Date(p.since).toLocaleDateString())}</span></div>
        <button class="btn small ghost" data-forget="${esc(p.token_sha256)}">Remove</button></div>`).join("") + `</details>`;
  }
  setHTML($("#compList"), html, () => {
    $("#compList").querySelectorAll("[data-mk]").forEach((i) => {
      i.onchange = () => {
        const name = i.closest("[data-name]").dataset.name, k = i.dataset.mk;
        act(() => api("/api/server/worker-settings", { name, [k]: i.checked }));
      };
    });
    $("#tgLocal").onchange = (e) => act(() => api("/api/settings", { server_renders: e.target.checked }));
    $("#compList").querySelectorAll("[data-allow],[data-refuse]").forEach((b) => {
      const allow = !!b.dataset.allow;
      b.onclick = () => act(async () => {
        const r = await api("/api/server/join-decide", { id: b.dataset.allow || b.dataset.refuse, allow });
        toast(allow ? r.name + " joined the farm." : r.name + " was refused.");
      });
    });
    $("#compList").querySelectorAll("[data-forget]").forEach((b) => {
      b.onclick = () => { if (window.confirm("Remove this computer from the farm? It will have to ask to join again.")) act(() => api("/api/server/forget-worker", { token_sha256: b.dataset.forget })); };
    });
  });
}

// The settings of another computer, changed from here when it lets this
// farm manage it (its "Let the farm manage this computer" switch).
function remoteSettings(w) {
  if (w.local) return "";
  if (w.manage === "on") {
    const items = [["enabled", "Renders", w.enabled], ["use_gpu", "Uses its GPU", w.use_gpu], ["low_priority", "Stays usable", w.low_priority]];
    return `<div class="msets" data-name="${esc(w.name)}">` +
      items.map(([k, label, on]) => `<label class="check"><input type="checkbox" data-mk="${k}" ${on ? "checked" : ""} ${w.pending ? "disabled" : ""}> ${label}</label>`).join("") +
      (w.pending ? `<span class="small muted">applying…</span>` : "") + `</div>`;
  }
  return `<div class="detail">Its settings can be changed from here once it runs this server's version (it updates itself).</div>`;
}

function renderFarmInfo(sv) {
  const bl = sv.blender || {};
  const html = `<h2>Blender <span class="grow"></span><button class="btn small" id="btnBl">Change</button></h2>
    <div class="farm-blender"><b>${esc(bl.version || "…")}</b><span class="muted small">used by every computer</span></div>
    <div class="path" style="margin:6px 0 10px">${esc(bl.path || "")}</div>
    <div class="small muted">A computer without this exact version gets the official build from blender.org by itself.</div>
    <div id="blList"></div>
`;
  setHTML($("#farmInfo"), html, () => {
    $("#btnBl").onclick = () => act(async () => {
      const list = await api("/api/server/blenders");
      $("#blList").innerHTML = `<div class="recent">` + list.map((b, i) => `<button class="chip" data-i="${i}">${esc(b.version)} · ${esc(b.portable ? "downloaded by the app" : b.path)}</button>`).join("") + `</div>`;
      $("#blList").querySelectorAll(".chip").forEach((c) => {
        c.onclick = () => act(async () => { await api("/api/server/blender", { path: list[+c.dataset.i].path }); $("#blList").innerHTML = ""; $("#farmInfo").dataset.h = ""; });
      });
    });
  });
}

const statusWords = { preparing: "Checking the file", ready: "Ready to start", rendering: "Rendering", encoding: "Making the video", paused: "Paused", done: "Done", failed: "Problem", canceled: "Canceled" };

function renderJobs(jobs) {
  const box = $("#jobs");
  const ids = new Set(jobs.map((j) => j.id));
  for (const id in jobEls) {
    if (!ids.has(id)) { jobEls[id].remove(); delete jobEls[id]; }
  }
  let prev = null;
  for (const j of jobs) {
    let el = jobEls[j.id];
    if (!el) {
      el = document.createElement("section");
      el.className = "job";
      el.innerHTML = `<div class="job-head"></div><div class="msgs"></div><div class="formbox"></div>`;
      jobEls[j.id] = el;
    }
    if (prev ? prev.nextSibling !== el : box.firstChild !== el) {
      if (prev) prev.after(el); else box.prepend(el);
    }
    prev = el;
    renderJob(el, j);
  }
}

function renderJob(el, j) {
  const st = j.status === "rendering" && j.encode && j.encode.state === "running" ? "encoding" : j.status;
  const info = j.info || {};
  const started = j.status !== "ready" && j.status !== "preparing";
  const thumb = j.has_thumb ? `style="background-image:url('/api/server/frame?id=${j.id}&t=${j.thumb_stamp}')"` : "";
  let actions = "";
  if (j.status === "rendering") actions += (j.stuck ? btn("unblock", "↻ Try again", "primary") : "") + btn("pause", "⏸ Pause") + btn("cancel", "✕ Cancel", "danger");
  if (j.status === "paused") actions += btn("resume", "▶ Resume") + btn("cancel", "✕ Cancel", "danger");
  if ((j.status === "failed" || j.status === "canceled") && j.frames && j.frames.length) actions += btn("retry", j.done >= j.total ? "↻ Make the video again" : `↻ Render the ${j.total - j.done} missing frames`);
  if (started) actions += btn("open-folder", "📂 Open folder");
  if (j.video) actions += btn("open-video", "▶ Play video");
  if (j.status !== "rendering" && j.status !== "preparing") actions += btn("remove", "Remove from list", "ghost");

  let stats = "";
  if (started) {
    stats = `<div class="stats"><span class="big"><b>${j.done}</b> / ${j.total} frames</span>
      ${j.elapsed ? `<span>Time <b>${esc(j.elapsed)}</b></span>` : ""}
      ${j.eta ? `<span>About <b>${esc(j.eta)}</b> left</span>` : ""}
      ${st === "encoding" ? `<span>Making the video…</span>` : ""}</div>
      <div class="bar"><i style="width:${j.percent.toFixed(1)}%"></i></div>`;
  } else if (j.status === "preparing") {
    stats = `<div class="stats">Opening the file in Blender and packing its textures…</div><div class="bar indet"><i></i></div>`;
  } else if (j.status === "ready") {
    stats = `<div class="facts">
      <span class="fact">Scene <b>${esc(info.scene)}</b></span>
      <span class="fact">Engine <b>${esc(engineName(info.engine))}</b></span>
      <span class="fact">Camera <b>${esc(info.camera || "none")}</b></span>
      <span class="fact">${info.frame_end - info.frame_start + 1} frames at <b>${+(info.fps || 0).toFixed(3)} fps</b></span>
      <span class="fact">Packed file <b>${(j.size / 1e6).toFixed(1)} MB</b></span></div>`;
  }
  const head = `${j.has_thumb ? `<div class="thumb" ${thumb}></div>` : ""}
    <div class="meta"><div class="job-name">${esc(j.name)} <span class="status ${st}">${esc(statusWords[st] || st)}</span></div>
    <div class="job-src">${esc(j.source)}</div>${stats}<div class="actions">${actions}</div></div>`;
  const headEl = $(".job-head", el);
  setHTML(headEl, head, () => {
    headEl.querySelectorAll("[data-act]").forEach((b) => {
      b.onclick = () => {
        const a = b.dataset.act;
        if (a === "cancel" && !window.confirm("Cancel this render? Frames already made are kept.")) return;
        act(() => api("/api/server/action", { id: j.id, action: a }));
      };
    });
  });

  let msgs = "";
  if (j.error && (j.status === "failed")) msgs += `<div class="err">${esc(j.error)}</div>`;
  if (j.stuck && j.status === "rendering") msgs += `<div class="err">${esc(j.stuck)}</div>`;
  const warns = (info.warnings || []);
  if (warns.length && (j.status === "ready" || j.status === "failed")) msgs += `<div class="warn"><b>Good to know</b><ul>${warns.map((w) => `<li>${esc(w)}</li>`).join("")}</ul></div>`;
  setHTML($(".msgs", el), msgs, () => {
  });

  const fb = $(".formbox", el);
  if (j.status === "ready") {
    if (!fb.dataset.built) { fb.dataset.built = "1"; buildForm(fb, j); }
    updDenoise(fb, j);
  } else if (fb.dataset.built) {
    fb.innerHTML = ""; delete fb.dataset.built;
  }
}

function btn(a, label, cls = "") { return `<button class="btn small ${cls}" data-act="${a}">${label}</button>`; }

function engineName(e) {
  if (!e) return "?";
  if (e === "CYCLES") return "Cycles";
  if (e.includes("EEVEE")) return "EEVEE";
  if (e.includes("WORKBENCH")) return "Workbench";
  return e;
}

// How a computer denoises this file, as measured on it (devices.go
// denoiseClass): computers that denoise on the same device give the same pixels.
function denoiseClass(dev, d, useGPU, osl) {
  if (!d || !d.on) return "none";
  const b = (dev && dev.backends) || [];
  let r = "CPU";
  if (useGPU && b.length) r = osl ? (b.includes("OPTIX") ? "OPTIX" : "CPU") : b[0];
  return ((dev && dev.denoise) || {})[`${r}|${d.denoiser}|${d.gpu ? 1 : 0}`] || "";
}
const CPU_DENOISE = "OpenImageDenoise on the CPU";

// The denoising choice, shown only when the computers would denoise
// differently (updated as computers come and go).
function updDenoise(fb, j) {
  const box = $("#fDenoise", fb);
  const d = j.info.denoise;
  if (!box || !d || !d.on) { if (box) box.innerHTML = ""; return; }
  const gpu = $("#fGpu", fb).checked, osl = !!j.info.osl;
  const refRaw = denoiseClass((S.server || {}).devices, d, gpu && S.settings.use_gpu, osl);
  const ref = refRaw || "not measured yet";
  const groups = {};
  for (const w of ((S.server && S.server.workers) || [])) {
    if (w.local || w.state === "paused") continue;
    const c = denoiseClass({ backends: w.backends, denoise: w.denoise }, d, gpu && w.use_gpu, osl) || "not measured yet";
    (groups[c] = groups[c] || []).push(w.name);
  }
  const same = groups[ref] || [];
  const other = Object.entries(groups).filter(([c]) => c !== ref);
  const key = ref + "|" + JSON.stringify(groups);
  if (box.dataset.key === key) return;
  const was = (box.querySelector("input[name=fDen]:checked") || {}).value;
  box.dataset.key = key;
  if (!other.length && refRaw) { box.innerHTML = ""; return; }
  const def = was || (ref.startsWith(CPU_DENOISE) || !refRaw ? "cpu" : "match");
  const opt = (v, label) => `<label class="check" style="display:block;margin:4px 0"><input type="radio" name="fDen" value="${v}" ${def === v ? "checked" : ""}> ${label}</label>`;
  box.innerHTML = `<div class="warn" style="margin:8px 0"><b>Denoising differs between computers.</b> This computer uses ${esc(ref)}; ${other.map(([c, n]) => `${esc(n.join(", "))}: ${esc(c)}`).join("; ")}.
    Different denoisers give slightly different pixels, which can flicker in an animation.
    ${refRaw ? "" : "How this computer denoises could not be measured, so it can't be the reference."}
    ${!refRaw ? "" : opt("match", `Only computers that denoise like this one (exactly as Blender here)${same.length ? ": this computer, " + esc(same.join(", ")) : ": this computer only"}`)}
    ${opt("cpu", ref.startsWith(CPU_DENOISE) ? "Every computer, with OpenImageDenoise on the CPU (as Blender here)" : "Every computer, with OpenImageDenoise on the CPU: the same denoiser everywhere, a little slower, slightly different from Blender here")}
    ${opt("any", "Every computer with its own denoiser (fastest)")}</div>`;
}

// The add-ons on in this computer's Blender: every computer renders with
// exactly the ticked ones.
function addonsRow(info, o, row) {
  const list = (info.addons || []).filter((a) => a !== "cycles");
  if (!list.length) return "";
  const on = new Set(o.addons || info.addons);
  const extra = new Set(info.addons_shipped || []), big = new Set(info.addons_here || info.addons_too_big || []);
  const label = (a) => a.replace(/^bl_ext\.[^.]+\./, "");
  return row("Add-ons", `<details class="adv" style="margin:0"><summary>${list.length} on in your Blender, the same on every computer</summary>
    <div class="small muted" style="margin:4px 0">Every computer renders with exactly these, as Blender here. Add-ons that are not part of Blender are sent to the other computers. Untick those this file does not need.</div>
    ${list.map((a) => `<label class="check" style="display:block"><input type="checkbox" data-addon="${esc(a)}" ${on.has(a) ? "checked" : ""}> ${esc(label(a))}${big.has(a) ? ' <span class="muted small">(works only on this computer: only this computer renders while it is on)</span>' : extra.has(a) ? ' <span class="muted small">(sent to the other computers)</span>' : ""}</label>`).join("")}</details>`);
}

function buildForm(fb, j) {
  const o = j.options;
  const info = j.info;
  const hasSamples = info.samples !== null && info.samples !== undefined;
  const row = (label, ctl) => `<div class="row"><label>${label}</label><div class="ctl">${ctl}</div></div>`;
  fb.innerHTML = `<div class="form">
    ${row("Frames", `from <input type="number" id="fStart" value="${o.frame_start}"> to <input type="number" id="fEnd" value="${o.frame_end}">
      <span class="hint">every</span> <input type="number" id="fStep" value="${o.frame_step}" min="1" style="width:64px"> <span class="hint" id="fCount"></span>`)}
    ${row("Size", `<input type="number" id="fPct" value="${o.resolution_percentage}" min="1" max="400" style="width:76px"> <span>% of ${info.resolution_x} × ${info.resolution_y}</span>
      <span class="hint" id="fSize"></span> <button class="btn small ghost" data-pct="50">50 %</button><button class="btn small ghost" data-pct="100">100 %</button>`)}
    ${hasSamples ? row("Quality (samples)", `<input type="number" id="fSamples" value="${o.samples}" min="1">
      <span class="hint">Lower is faster and noisier. The file says ${info.samples}.</span>`) : ""}
    ${row("Graphics cards", `<label class="check"><input type="checkbox" id="fGpu" ${o.use_gpu ? "checked" : ""}> Use each computer's GPU when it has one</label>${info.engine === "CYCLES" && info.cycles_device === "CPU" ? `<div class="small muted">The file is set to render on the CPU: turn this on for speed (the result can differ very slightly).</div>` : ""}`)}
    ${row("Video", `<label class="check"><input type="checkbox" id="fVideo" ${o.make_video ? "checked" : ""}> ${info.is_movie ? `Make the video this file is set to (${esc((info.file_ext || "").replace(".", "").toUpperCase() || "video")}, with its own settings)` : `Make an MP4 video at the end${info.has_sound ? " (with the scene's sound)" : ""}`}</label>`)}
    <div id="fDenoise"></div>
    ${addonsRow(info, o, row)}
    ${row("Save to", `<input class="out" id="fOut" value="${esc(o.output_dir)}"><button class="btn small" id="fBrowse">Change…</button>`)}
    <details class="adv"><summary>Advanced</summary>
      ${row("Frames per task", `<input type="number" id="fChunk" value="0" min="0" style="width:76px">
        <span class="hint">0 = automatic (about 4 tasks per computer). Each task starts Blender once.</span>`)}
    </details>
    <div class="go"><button class="btn primary big" id="fGo">▶ Start rendering</button>
      <span class="hint">Every connected computer starts at once. Others can join at any time.</span></div>
  </div>`;
  const upd = () => {
    const s = +$("#fStart", fb).value, e = +$("#fEnd", fb).value, st = Math.max(1, +$("#fStep", fb).value || 1);
    const n = e >= s ? Math.floor((e - s) / st) + 1 : 0;
    $("#fCount", fb).textContent = n ? `= ${n} frames` : "";
    const p = +$("#fPct", fb).value || 100;
    $("#fSize", fb).textContent = `→ ${Math.round(info.resolution_x * p / 100)} × ${Math.round(info.resolution_y * p / 100)} pixels`;
  };
  fb.querySelectorAll("input").forEach((i) => i.addEventListener("input", upd));
  $("#fGpu", fb).addEventListener("change", () => updDenoise(fb, j));
  fb.querySelectorAll("[data-pct]").forEach((b) => { b.onclick = () => { $("#fPct", fb).value = b.dataset.pct; upd(); }; });
  upd();
  $("#fBrowse", fb).onclick = () => act(async () => {
    const r = await api("/api/server/pick-folder?start=" + encodeURIComponent($("#fOut", fb).value), {});
    if (r.path) $("#fOut", fb).value = r.path;
  });
  $("#fGo", fb).onclick = () => act(async () => {
    const opts = {
      frame_start: +$("#fStart", fb).value, frame_end: +$("#fEnd", fb).value, frame_step: Math.max(1, +$("#fStep", fb).value || 1),
      resolution_percentage: +$("#fPct", fb).value || 100,
      samples: hasSamples ? (+$("#fSamples", fb).value || 0) : 0,
      use_gpu: $("#fGpu", fb).checked, make_video: $("#fVideo", fb).checked,
      output_dir: $("#fOut", fb).value.trim(), chunk_size: Math.max(0, +$("#fChunk", fb).value || 0),
      addons: [...fb.querySelectorAll("[data-addon]")].filter((c) => c.checked).map((c) => c.dataset.addon).concat((info.addons || []).filter((a) => a === "cycles")),
      denoise_mode: (fb.querySelector("input[name=fDen]:checked") || {}).value || "match",
    };
    $("#fGo", fb).disabled = true;
    try { await api("/api/server/start", { id: j.id, options: opts }); }
    catch (e) { $("#fGo", fb).disabled = false; throw e; }
  });
}

// ------------------------------------------------------------------ worker
function layoutWorker() {
  $("#main").innerHTML = `
    <section class="card rise"><div class="hero" id="wHero"></div><div id="wProg" style="margin-top:16px"></div></section>
    <div class="worker-grid">
      <section class="card rise"><h2>This computer</h2><div id="wSwitches"></div></section>
      <section class="card rise" id="wConn"></section>
    </div>`;
}

const heroIcons = { join: "🤝", searching: "📡", preparing: "⏳", ready: "✅", rendering: "🎞️", paused: "⏸", error: "⚠️" };
const heroTitles = { join: "Join a farm", searching: "Looking for the server", preparing: "Getting ready", ready: "Ready to help", rendering: "Rendering", paused: "Not taking part", error: "Something needs attention" };

function renderWorker() {
  const w = S.worker;
  if (!w) return;
  $("#wHero").className = "hero " + (w.level || "");
  setHTML($("#wHero"), `<div class="big-dot">${heroIcons[w.level] || "•"}</div>
    <div><h1>${esc(heroTitles[w.level] || w.level)}</h1><p>${esc(w.state)}</p></div>`);
  const p = w.progress || {};
  setHTML($("#wProg"), p.active ? `<div class="bar blue ${p.percent < 0 ? "indet" : ""}"><i style="width:${Math.max(0, p.percent)}%"></i></div>
    <div class="muted small" style="margin-top:4px">${esc(p.label)} ${p.total > 0 ? `${(p.done / 1e6).toFixed(0)} / ${(p.total / 1e6).toFixed(0)} MB` : ""}</div>` : (p.error ? `<div class="err" style="margin:0">${esc(p.error)}</div>` : ""));
  const st = S.settings;
  setHTML($("#wSwitches"), `
    ${sw("worker_enabled", "Take part in renders", "Turn off to keep this computer for yourself. Frames it was rendering go to the others.", st.worker_enabled)}
    ${sw("low_priority", "Keep this computer usable", "Blender runs at low priority: your programs stay smooth, renders slow down a little while you work.", st.low_priority)}
    ${sw("use_gpu", "Use the graphics card", "Much faster with Cycles on NVIDIA, AMD and Intel Arc graphics. Turn off if the GPU runs out of memory.", st.use_gpu)}`, () => {
    $("#wSwitches").querySelectorAll("input[data-k]").forEach((i) => {
      i.onchange = () => act(() => api("/api/settings", { [i.dataset.k]: i.checked }));
    });
  });
  const j = w.joining;
  const servers = w.servers || [];
  const serverRows = servers.map((x) => `<div class="comp small"><div class="info"><b>${esc(x.name)}</b> <span class="muted">${esc(x.address)}${x.version ? " · RenderRanch " + esc(x.version) : ""}</span></div>
    <button class="btn small primary" data-join="${esc(x.fingerprint)}">Join</button></div>`).join("");
  let joinHTML = "";
  if (j && j.status === "asking") {
    joinHTML = `<div class="banner info" style="margin:0 0 12px"><b>Asking ${esc(j.server)} to accept this computer</b><br>
      On the server's page, click <b>Allow</b>.${j.code ? ` Optional check: it shows the same code:<br><span class="bigcode">${esc(j.code)}</span>` : ""}
      <div><button class="btn small ghost" id="wJoinCancel">Cancel</button></div></div>`;
  } else if (j && j.status === "joined") {
    joinHTML = `<div class="banner info" style="margin:0 0 12px">✅ Joined the farm of <b>${esc(j.server)}</b>.</div>`;
  } else {
    if (j && j.status === "failed") joinHTML = `<div class="err" style="margin:0 0 10px">Could not join ${esc(j.server)}: ${esc(j.error)}</div>`;
    const needJoin = w.level === "join" || !(w.farms || []).length;
    if (needJoin) {
      joinHTML += `<div class="banner info" style="margin:0 0 12px"><b>Choose your server</b><br>
        <span class="small">This computer renders that server's files as the server itself does, scripts included, and the server manages its settings: choose your own server. Its page then shows this computer: click <b>Allow</b> there.</span><br>${serverRows ||
        `<span class="muted">No server found yet. Open RenderRanch on the computer that sends the renders and choose <b>Server</b> (same network), or type its address below.</span>`}</div>`;
    } else if (serverRows) {
      joinHTML += `<details class="adv" style="margin:0 0 10px" ${w.level === "searching" ? "open" : ""}><summary>Other servers on the network (${servers.length})</summary>
        <div class="small muted">Join another one to work for it too: this computer renders for whichever of its servers has a render going.</div>${serverRows}</details>`;
    }
  }
  for (const f of (w.farms || []).filter((x) => !x.confirmed)) {
    joinHTML = `<div class="banner info" style="margin:0 0 12px"><b>Keep working for ${esc(f.name)}?</b><br>
      This computer joined it automatically with an older version. A server this computer works for now renders its files here as on its own computer, scripts included, and manages this computer's settings.
      <div style="margin-top:8px"><button class="btn small primary" data-confirm-farm="${esc(f.server_id)}">Keep working for it</button>
      <button class="btn small ghost" data-forget-farm="${esc(f.server_id)}">Forget it</button></div></div>` + joinHTML;
  }
  const farms = (w.farms || []).filter((f) => f.confirmed).map((f) => `<div class="comp small"><div class="info">${esc(f.name)}${f.current ? ' <span class="tag">working for it now</span>' : ""} <span class="muted">joined ${esc(new Date(f.since).toLocaleDateString())}</span></div>
    <button class="btn small ghost" data-forget-farm="${esc(f.server_id)}">Forget</button></div>`).join("");
  setHTML($("#wConn"), joinHTML + `<h2>Server</h2>
    <div>${w.server ? `<b>${esc(w.server)}</b> <span class="muted">${esc(w.address)}</span>` : `<span class="muted">Not found yet</span>`}</div>
    ${w.blender ? `<div class="small muted" style="margin-top:6px">Blender ${esc(w.blender)}${w.device ? " · " + esc(w.device) : ""}</div>` : ""}
    <details class="adv" ${st.server_address ? "open" : ""}><summary>Connect to a server by its address</summary>
      <div class="row" style="display:flex;gap:8px;align-items:center;margin-top:6px">
        <input id="wAddr" placeholder="e.g. 192.168.1.20 (empty = find it automatically)" value="${esc(st.server_address || "")}" style="flex:1">
        <button class="btn small" id="wAddrSave">Save</button></div>
      <div class="small muted" style="margin-top:6px">Only needed when automatic discovery is blocked (some routers, VPNs or virtual machines).</div>
    </details>
    ${farms ? `<details class="adv" open><summary>Servers this computer works for</summary>${farms}</details>` : ""}`, () => {
    $("#wAddrSave").onclick = () => act(() => api("/api/settings", { server_address: $("#wAddr").value.trim() }));
    $("#wConn").querySelectorAll("[data-join]").forEach((b) => {
      b.onclick = () => act(() => api("/api/worker/join", { fingerprint: b.dataset.join }));
    });
    $("#wConn").querySelectorAll("[data-confirm-farm]").forEach((b) => {
      b.onclick = () => act(() => api("/api/worker/confirm", { server_id: b.dataset.confirmFarm }));
    });
    const jc = $("#wJoinCancel");
    if (jc) jc.onclick = () => act(() => api("/api/worker/join", { cancel: true }));
    $("#wConn").querySelectorAll("[data-forget-farm]").forEach((b) => {
      b.onclick = () => { if (window.confirm("Forget this farm? This computer stops rendering for it until it joins again.")) act(() => api("/api/worker/forget", { server_id: b.dataset.forgetFarm })); };
    });
  });
}

function sw(k, title, desc, on) {
  return `<div class="switch"><div class="txt"><b>${esc(title)}</b><span>${esc(desc)}</span></div>
    <label class="toggle"><input type="checkbox" data-k="${k}" ${on ? "checked" : ""}><i></i></label></div>`;
}
