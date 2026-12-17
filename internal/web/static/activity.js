// Mission control for admins: a chip in the top bar that opens a floating box
// with what the server does in the background, and its latest errors. The
// server pushes a snapshot whenever something changes (one open stream, no
// polling); the box redraws from it.
import { h } from "./lib.js";
import { icon } from "./ui.js";

const STREAM = "/api/v1/admin/activity/stream";
const FILTERS = [["all", "All"], ["running", "Running"], ["error", "Errors"]];
const STATUS = { running: "Running", error: "Error", idle: "Idle" };

const view = { items: [], errors: [], at: null, live: false, open: false, filter: "all" };
let source = null;
let chip = null;
let panel = null;
let badge = null;

// startActivity opens the stream, once. stopActivity ends it (sign out, or a
// change of organization, which changes what the stream shows).
export function startActivity() {
  if (source) return;
  source = new EventSource(STREAM);
  source.addEventListener("activity", (e) => {
    Object.assign(view, JSON.parse(e.data), { live: true });
    draw();
  });
  source.addEventListener("signedout", stopActivity);
  source.onerror = () => { view.live = false; draw(); };
}

export function stopActivity() {
  if (source) source.close();
  source = null;
  Object.assign(view, { items: [], errors: [], live: false, open: false });
  if (panel) panel.remove();
  panel = null;
  chip = null;
}

// activityChip is the top bar button. It is one element, moved into each new
// top bar, so it keeps its state.
export function activityChip() {
  startActivity();
  if (!chip) {
    badge = h("span", { class: "activity-badge" });
    chip = h("button", { type: "button", class: "ghost activity-chip", "aria-controls": "activity-panel",
      "aria-label": "Background activity", title: "Background activity", onclick: toggle },
    icon("sync", { size: 20 }), h("span", { class: "activity-label" }, "Activity"), badge);
    document.addEventListener("keydown", (e) => { if (e.key === "Escape" && view.open) toggle(); });
    draw();
  }
  return chip;
}

function toggle() {
  view.open = !view.open;
  if (view.open && !panel) {
    panel = h("section", { id: "activity-panel", class: "activity-panel", "aria-label": "Background activity" });
    document.body.append(panel);
  }
  if (!view.open && panel) { panel.remove(); panel = null; chip.focus(); }
  draw();
}

const count = (status) => view.items.filter((i) => status === "all" || i.status === status).length;

function draw() {
  if (!chip) return;
  const errors = count("error");
  const n = errors || count("running");
  badge.textContent = view.live ? String(n) : "!";
  badge.className = "activity-badge" + (errors || !view.live ? " bad" : n ? "" : " quiet");
  chip.setAttribute("aria-expanded", String(view.open));
  chip.classList.toggle("on", view.open);
  if (panel) drawPanel();
}

function drawPanel() {
  const list = panel.querySelector(".activity-list");
  const scroll = list ? list.scrollTop : 0;
  panel.replaceChildren(header(), filters(), rows(), latestErrors());
  panel.querySelector(".activity-list").scrollTop = scroll;
}

function header() {
  const at = view.at ? new Date(view.at).toLocaleTimeString() : "";
  return h("div", { class: "activity-head" },
    h("div", null,
      h("h2", null, "Background activity"),
      h("p", { class: "activity-live" + (view.live ? "" : " off") },
        h("span", { class: "dot", "aria-hidden": "true" }), view.live ? `Live, ${at}` : "Reconnecting")),
    h("button", { type: "button", class: "icon-btn", title: "Collapse", "aria-label": "Collapse background activity", onclick: toggle },
      icon("close", { size: 20 })));
}

function filters() {
  return h("div", { class: "activity-filters", role: "group", "aria-label": "Show" },
    FILTERS.map(([id, label]) => h("button", { type: "button", class: "chip" + (view.filter === id ? " on" : ""),
      "aria-pressed": String(view.filter === id), onclick: () => { view.filter = id; draw(); } },
    `${label} ${count(id)}`)));
}

function rows() {
  const shown = view.items.filter((i) => view.filter === "all" || i.status === view.filter);
  return h("div", { class: "activity-list" },
    shown.length ? shown.map(row) : h("p", { class: "activity-empty" }, "Nothing here right now."));
}

function row(i) {
  const bar = i.pct == null ? null : h("div", { class: "activity-progress" },
    h("div", { class: "track" }, h("div", { class: "fill " + i.status, style: { width: i.pct + "%" } })),
    h("span", null, i.pct + "%"));
  return h("div", { class: "activity-row" },
    h("div", { class: "activity-main" },
      h("div", null, h("strong", null, i.name), h("div", { class: "activity-detail" }, i.detail || "")),
      h("span", { class: "activity-status " + i.status }, STATUS[i.status] || i.status)),
    bar,
    i.error ? h("p", { class: "activity-error", role: "alert" }, i.error) : null);
}

function latestErrors() {
  return h("div", { class: "activity-errors" },
    h("h3", null, "Latest errors"),
    view.errors.length ? view.errors.map((e) => h("p", null,
      h("time", { datetime: e.at }, new Date(e.at).toLocaleTimeString()), " ",
      h("strong", null, e.where), " ", e.text)) : h("p", { class: "activity-empty" }, "No errors."));
}
