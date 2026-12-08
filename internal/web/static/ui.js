// Interface building blocks: icons, icon buttons, popovers, menus,
// context menus, step-by-step confirmations and resizable columns.
// Everything is built with h() and SVG elements, never HTML strings.
import { h, toast } from "./lib.js";
import { PATHS } from "./icons-data.js";

const SVG = "http://www.w3.org/2000/svg";

// icon returns a Material Design icon. Without a label it is decorative and
// hidden from screen readers; the surrounding control carries the name.
export function icon(name, { size = 20, label, cls = "" } = {}) {
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("width", size);
  svg.setAttribute("height", size);
  svg.setAttribute("class", ("icon " + cls).trim());
  if (label) {
    svg.setAttribute("role", "img");
    svg.setAttribute("aria-label", label);
  } else {
    svg.setAttribute("aria-hidden", "true");
  }
  const path = document.createElementNS(SVG, "path");
  path.setAttribute("d", PATHS[name] || PATHS["information-outline"]);
  path.setAttribute("fill", "currentColor");
  svg.append(path);
  return svg;
}

// iconButton is a button showing an icon, named by label (as tooltip and
// for screen readers). With text: true the label is also shown.
export function iconButton(name, label, onclick, { cls = "", text = false, pressed, disabled, size = 20, type = "button" } = {}) {
  return h("button", {
    type, class: ("icon-btn " + (text ? "with-text " : "") + cls).trim(), title: label, "aria-label": text ? null : label,
    "aria-pressed": pressed === undefined ? null : String(!!pressed), disabled, onclick,
  }, icon(name, { size }), text ? h("span", null, label) : null);
}

// ---- popovers ----

let current = null; // the open popover: { el, close }

export function closePopover() {
  if (current) current.close();
}

// place positions a fixed element next to an anchor element or point,
// flipping above or to the left when there is no room, and keeping it in
// the viewport.
function place(el, anchor, { side = "bottom", align = "start" } = {}) {
  const r = anchor instanceof Element ? anchor.getBoundingClientRect()
    : { left: anchor.x, right: anchor.x, top: anchor.y, bottom: anchor.y, width: 0, height: 0 };
  el.style.left = "0px";
  el.style.top = "0px";
  const w = el.offsetWidth, ht = el.offsetHeight, vw = innerWidth, vh = innerHeight, m = 8;
  let x, y;
  if (side === "right") {
    x = r.right + 4 + w > vw - m ? r.left - w - 4 : r.right + 4;
    y = r.top;
  } else {
    x = align === "end" ? r.right - w : r.left;
    y = r.bottom + 4 + ht > vh - m && r.top - 4 - ht > m ? r.top - ht - 4 : r.bottom + 4;
  }
  el.style.left = Math.max(m, Math.min(x, vw - w - m)) + "px";
  el.style.top = Math.max(m, Math.min(y, vh - ht - m)) + "px";
}

// On phones, popovers and menus are bottom sheets: easy to reach with a
// thumb, and never cut off at the edge of a small screen.
export const narrow = () => matchMedia("(max-width: 760px)").matches;

const FOCUSABLE = "button:not([disabled]), [href], input:not([disabled]), select, textarea, [tabindex]:not([tabindex='-1'])";

// popover opens a panel anchored to an element or a point {x, y}. build
// receives close and replace(newBuild) and returns the content. It closes
// on Escape, on a click outside and when the window is resized.
export function popover(anchor, build, { side, align, cls = "", label, role = "dialog", onClose } = {}) {
  closePopover();
  const sheet = narrow();
  const el = h("div", { class: ("popover " + cls + (sheet ? " sheet" : "")).trim(), role, "aria-label": label || null, tabindex: "-1" });
  const backdrop = sheet ? h("div", { class: "sheet-backdrop", "aria-hidden": "true" }) : null;
  const returnFocus = document.activeElement;
  const width = innerWidth;
  let done = false;
  const close = () => {
    if (done) return;
    done = true;
    el.remove();
    backdrop?.remove();
    document.removeEventListener("pointerdown", outside, true);
    document.removeEventListener("keydown", keys, true);
    window.removeEventListener("resize", resized);
    if (current && current.el === el) current = null;
    if (returnFocus && returnFocus.isConnected && el.contains(document.activeElement || el)) returnFocus.focus();
    else if (returnFocus && returnFocus.isConnected && !document.querySelector("dialog[open]")) returnFocus.focus({ preventScroll: true });
    if (onClose) onClose();
  };
  const replace = (next) => {
    el.replaceChildren(next(close, replace));
    if (!sheet) place(el, anchor, { side, align });
    focusFirst();
  };
  // On touch screens, focusing a text field would open the keyboard
  // unasked: focus the sheet itself instead.
  const focusFirst = () => {
    const f = sheet ? null : el.querySelector("[autofocus]") || el.querySelector(FOCUSABLE);
    (f || el).focus({ preventScroll: true });
  };
  // The on-screen keyboard resizes the window; only a new width (turning
  // the phone, resizing a desktop window) moves the anchor.
  const resized = () => { if (innerWidth !== width) close(); };
  const outside = (e) => {
    if (!el.contains(e.target) && !(anchor instanceof Element && anchor.contains(e.target))) close();
  };
  const keys = (e) => {
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); close(); }
    if (e.key === "Tab") { // keep focus inside
      const items = [...el.querySelectorAll(FOCUSABLE)];
      if (!items.length) return;
      const first = items[0], last = items[items.length - 1];
      if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
      else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
    }
  };
  // Inside a modal dialog, popovers must live in it to be clickable.
  const host = (anchor instanceof Element && anchor.closest("dialog[open]")) || document.body;
  if (backdrop) host.append(backdrop);
  host.append(el);
  el.append(build(close, replace));
  if (!sheet) place(el, anchor, { side, align });
  document.addEventListener("pointerdown", outside, true);
  document.addEventListener("keydown", keys, true);
  window.addEventListener("resize", resized);
  current = { el, close };
  focusFirst();
  return { el, close, replace };
}

// ---- menus ----

// menu opens a menu of items next to an anchor (or at a point):
//   { label, icon, action, danger, disabled, checked, hint, items }
//   "-" for a separator.
// An item with items (an array or a function returning one, possibly a
// promise) opens that submenu in place, with a Back item.
export function menu(anchor, items, opts = {}) {
  return popover(anchor, (close, replace) => menuBody(items, close, replace, null), { ...opts, cls: "menu " + (opts.cls || ""), role: "menu" });
}

function menuBody(items, close, replace, back) {
  const list = h("div", { class: "menu-items" });
  const all = back ? [{ label: back.label, icon: "chevron-left", action: back.go, keep: true }, "-", ...items] : items;
  for (const it of all) {
    if (!it) continue;
    if (it === "-") { list.append(h("div", { class: "menu-sep", role: "separator" })); continue; }
    if (it.heading) { list.append(h("div", { class: "menu-heading" }, it.heading)); continue; }
    const btn = h("button", {
      type: "button", role: it.checked === undefined ? "menuitem" : "menuitemcheckbox",
      "aria-checked": it.checked === undefined ? null : String(!!it.checked),
      class: "menu-item" + (it.danger ? " danger" : ""), disabled: it.disabled, title: it.title || null,
      "aria-haspopup": it.items ? "menu" : null,
    },
    it.checked !== undefined ? icon("check", { cls: "menu-check" + (it.checked ? "" : " off") })
      : icon(it.icon || "chevron-right", { cls: it.icon ? "" : "blank" }),
    h("span", { class: "menu-label" }, it.label),
    it.hint ? h("span", { class: "menu-hint" }, it.hint) : null,
    it.items ? icon("chevron-right", { cls: "menu-more" }) : null);
    btn.addEventListener("click", async () => {
      if (it.items) {
        const sub = typeof it.items === "function" ? await it.items() : it.items;
        replace((c, r) => menuBody(sub, c, r, { label: it.label, go: () => replace((c2, r2) => menuBody(items, c2, r2, back)) }));
        return;
      }
      if (!it.keep) close();
      try { await it.action?.(btn); } catch (err) { toast(err.message, "bad"); }
    });
    list.append(btn);
  }
  list.addEventListener("keydown", (e) => {
    const btns = [...list.querySelectorAll(".menu-item:not([disabled])")];
    const i = btns.indexOf(document.activeElement);
    const go = (n) => { e.preventDefault(); btns[(n + btns.length) % btns.length]?.focus(); };
    if (e.key === "ArrowDown") go(i + 1);
    else if (e.key === "ArrowUp") go(i - 1);
    else if (e.key === "Home") go(0);
    else if (e.key === "End") go(btns.length - 1);
    else if (e.key === "ArrowRight" && document.activeElement?.getAttribute("aria-haspopup")) { e.preventDefault(); document.activeElement.click(); }
    else if (e.key === "ArrowLeft" && back) { e.preventDefault(); back.go(); }
  });
  return list;
}

// contextMenu opens a menu for a contextmenu event: at the pointer, or at
// the element when opened from the keyboard (Shift+F10 or the menu key).
// The browser's own menu stays available: with Shift, in text fields, on
// links and on selected text.
export function contextMenu(e, items) {
  const sel = window.getSelection && window.getSelection();
  if (e.shiftKey || e.target.closest?.("input, textarea, a[href]") ||
    (sel && !sel.isCollapsed && sel.containsNode && sel.containsNode(e.target, true))) {
    e.stopPropagation();
    return null;
  }
  e.preventDefault();
  e.stopPropagation();
  const fromKeyboard = e.clientX === 0 && e.clientY === 0;
  const at = fromKeyboard ? e.currentTarget : { x: e.clientX, y: e.clientY };
  return menu(at, typeof items === "function" ? items() : items);
}

// The click (and Android's contextmenu) that ends a long press is
// swallowed page-wide: the long press may have redrawn the element under
// the finger, so the element that gets the click can be a new one.
let lastLongPress = 0;
const afterLongPress = (e) => {
  if (Date.now() - lastLongPress < 800) { e.preventDefault(); e.stopPropagation(); }
};
document.addEventListener("click", afterLongPress, true);
document.addEventListener("contextmenu", afterLongPress, true);
document.addEventListener("pointerdown", () => { lastLongPress = 0; }, true); // a new touch is a new action

// onLongPress calls fn(event) when a finger rests on el for half a second
// without moving.
export function onLongPress(el, fn) {
  let timer = 0, start = null;
  const cancel = () => { clearTimeout(timer); timer = 0; };
  el.addEventListener("pointerdown", (e) => {
    // The innermost element with a long press gets it.
    if (e.pointerType !== "touch" || e.longPressTaken) return;
    e.longPressTaken = true;
    start = { x: e.clientX, y: e.clientY };
    cancel();
    timer = setTimeout(() => {
      timer = 0;
      lastLongPress = Date.now();
      navigator.vibrate?.(10);
      fn({ type: "longpress", target: e.target, currentTarget: el, clientX: start.x, clientY: start.y,
        preventDefault() {}, stopPropagation() {}, shiftKey: false });
    }, 500);
  });
  el.addEventListener("pointermove", (e) => {
    if (timer && start && Math.hypot(e.clientX - start.x, e.clientY - start.y) > 10) cancel();
  });
  for (const t of ["pointerup", "pointercancel", "pointerleave"]) el.addEventListener(t, cancel);
  // Android sends contextmenu for a long press, sometimes before our timer:
  // then that is the long press.
  el.addEventListener("contextmenu", (e) => {
    if (!timer) return;
    cancel();
    e.preventDefault();
    e.stopImmediatePropagation();
    lastLongPress = Date.now();
    fn({ type: "longpress", target: e.target, currentTarget: el, clientX: e.clientX, clientY: e.clientY,
      preventDefault() {}, stopPropagation() {}, shiftKey: false });
  }, true);
  return el;
}

// onContext wires a context menu to an element: right-click, the menu
// key, or a long press on a touch screen (unless touch is false, where a
// long press must keep selecting text).
export function onContext(el, items, { touch = true } = {}) {
  el.addEventListener("contextmenu", (e) => contextMenu(e, items));
  if (touch) onLongPress(el, (e) => menu({ x: e.clientX, y: e.clientY }, typeof items === "function" ? items() : items));
  return el;
}

// ---- confirmations in a popover ----

// confirmPopover asks to confirm an action next to the control that started
// it. A list of choices first lets the user pick a variant, then the same
// popover turns into the confirmation for that choice.
export function confirmPopover(anchor, { title, message, choices, confirmLabel = "Confirm", danger = false, action }) {
  const confirmStep = (choice) => (close) => {
    const btn = h("button", { type: "button", class: (choice?.danger ?? danger) ? "danger solid" : "primary", autofocus: true },
      choice?.confirmLabel || confirmLabel);
    const err = h("p", { class: "result bad", role: "alert", hidden: true });
    btn.addEventListener("click", async () => {
      btn.disabled = true;
      try { await action(choice?.value); close(); } catch (e) { err.hidden = false; err.textContent = e.message; btn.disabled = false; }
    });
    return h("div", { class: "pop-body" },
      h("h3", { class: "pop-title" }, choice?.confirmTitle || title),
      h("p", null, choice?.confirmMessage || message),
      err,
      h("div", { class: "pop-actions" }, h("button", { type: "button", onclick: close }, "Cancel"), btn));
  };
  if (!choices) return popover(anchor, confirmStep(null), { label: title, cls: "confirm" });
  return popover(anchor, (close, replace) => h("div", { class: "pop-body" },
    h("h3", { class: "pop-title" }, title),
    message ? h("p", null, message) : null,
    h("div", { class: "pop-choices" }, choices.map((c) => h("button", {
      type: "button", class: "pop-choice" + (c.danger ? " danger" : ""), disabled: c.disabled,
      onclick: () => replace(confirmStep(c)),
    }, icon(c.icon || "chevron-right"), h("span", null, h("strong", null, c.label), c.help ? h("small", null, c.help) : null)))),
    h("div", { class: "pop-actions" }, h("button", { type: "button", onclick: close }, "Cancel"))), { label: title, cls: "confirm" });
}

// ---- resizable columns ----

// splitter returns a handle that resizes a column by dragging (or with the
// arrow keys), storing the width in the browser. The width is written to a
// CSS variable on the layout element.
export function splitter(layout, varName, key, { min, max, initial, label }) {
  const read = () => {
    try { const v = Number(localStorage.getItem(key)); return v >= min && v <= max ? v : initial; } catch { return initial; }
  };
  let width = read();
  const apply = () => {
    layout.style.setProperty(varName, width + "px");
    handle.setAttribute("aria-valuenow", String(width));
  };
  const save = () => { try { localStorage.setItem(key, String(width)); } catch { /* per-session only */ } };
  const handle = h("div", {
    class: "splitter", role: "separator", tabindex: "0", "aria-orientation": "vertical", "aria-label": label,
    "aria-valuemin": String(min), "aria-valuemax": String(max), title: `${label}: drag, or use the arrow keys. Double-click resets.`,
  });
  handle.addEventListener("pointerdown", (e) => {
    e.preventDefault();
    handle.setPointerCapture(e.pointerId);
    const startX = e.clientX, startW = width;
    document.body.classList.add("resizing");
    const move = (ev) => { width = Math.max(min, Math.min(max, startW + ev.clientX - startX)); apply(); };
    const up = () => {
      handle.removeEventListener("pointermove", move);
      document.body.classList.remove("resizing");
      save();
    };
    handle.addEventListener("pointermove", move);
    handle.addEventListener("pointerup", up, { once: true });
    handle.addEventListener("pointercancel", up, { once: true });
  });
  handle.addEventListener("keydown", (e) => {
    const step = e.shiftKey ? 64 : 16;
    if (e.key === "ArrowLeft") width = Math.max(min, width - step);
    else if (e.key === "ArrowRight") width = Math.min(max, width + step);
    else return;
    e.preventDefault();
    apply();
    save();
  });
  handle.addEventListener("dblclick", () => { width = initial; apply(); save(); });
  apply();
  return handle;
}
