// Small helpers shared by every view: DOM building, API calls, forms,
// dialogs, toasts and formatting. No external dependencies.

// h builds an element. Children are added as text nodes unless they are
// already nodes, so untrusted values can never inject HTML.
export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "value") el.value = v;
    else if (k === "checked") el.checked = !!v;
    else if (k === "style") Object.assign(el.style, v); // an object: style attributes are blocked by the CSP
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : String(c));
  }
  return el;
}

// ---- API ----

export class ApiError extends Error {
  constructor(p) {
    super(p.detail || p.title || "The request failed.");
    this.status = p.status;
    this.code = p.code;
    this.field = p.field;
  }
}

let onAuthError = () => {};
export function setAuthErrorHandler(fn) { onAuthError = fn; }

export async function api(method, path, body) {
  const opts = { method, credentials: "same-origin", headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch("/api/v1" + path, opts);
  } catch {
    throw new ApiError({ status: 0, detail: "Cannot reach the server. Check your network connection." });
  }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok && !data.detail && !data.title) {
    data.detail = res.status === 502 || res.status === 504
      ? `The request failed (HTTP ${res.status}): the server, or a reverse proxy in front of it, gave up waiting. If you use a reverse proxy, raise its timeout to at least 6 minutes.`
      : `The request failed (HTTP ${res.status}).`;
  }
  if (!res.ok) {
    const err = new ApiError({ status: res.status, ...data });
    if (["unauthenticated", "password_change_required", "mfa_setup_required"].includes(err.code)) onAuthError(err);
    throw err;
  }
  return data;
}

// apiStream posts a request whose answer streams as newline-delimited JSON
// events (see the AI endpoints). onEvent gets every event; the "done" event
// is returned, and an "error" event is thrown as an ApiError.
export async function apiStream(path, body, onEvent) {
  let res;
  try {
    res = await fetch("/api/v1" + path, {
      method: "POST", credentials: "same-origin",
      headers: { "Content-Type": "application/json" }, body: JSON.stringify({ ...body, stream: true }),
    });
  } catch {
    throw new ApiError({ status: 0, detail: "Cannot reach the server. Check your network connection." });
  }
  if (!res.ok || !(res.headers.get("Content-Type") || "").startsWith("application/x-ndjson")) {
    const data = await res.json().catch(() => ({}));
    if (!data.detail && !data.title) {
      data.detail = res.status === 502 || res.status === 504
        ? `The request failed (HTTP ${res.status}): the server, or a reverse proxy in front of it, gave up waiting.`
        : `The request failed (HTTP ${res.status}).`;
    }
    const err = new ApiError({ status: res.status, ...data });
    if (["unauthenticated", "password_change_required", "mfa_setup_required"].includes(err.code)) onAuthError(err);
    throw err;
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  for (;;) {
    let chunk;
    try { chunk = await reader.read(); } catch {
      throw new ApiError({ detail: "The connection to the server was lost while the answer was being written. Try again." });
    }
    buf += decoder.decode(chunk.value || new Uint8Array(), { stream: !chunk.done });
    let nl;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).trim();
      buf = buf.slice(nl + 1);
      if (!line) continue;
      const ev = JSON.parse(line);
      if (ev.type === "error") throw new ApiError({ status: 502, title: ev.title, detail: ev.detail });
      if (onEvent) onEvent(ev);
      if (ev.type === "done") { reader.cancel().catch(() => {}); return ev; }
    }
    if (chunk.done) throw new ApiError({ detail: "The answer ended unexpectedly. A reverse proxy may have cut the connection; try again." });
  }
}

// streamText keeps the visible text of a streamed answer: delta events
// append, thinking events report progress. render(text, thinking) runs on
// each change.
export function streamText(render) {
  let text = "";
  return (ev) => {
    if (ev.type === "delta") { text += ev.text; render(text, false); }
    else if (ev.type === "thinking" && !text) render("", true);
  };
}

// ---- toasts ----

export function toast(message, kind = "ok") {
  const el = h("div", { class: "toast" + (kind === "bad" ? " bad" : "") }, message);
  document.getElementById("toasts").append(el);
  setTimeout(() => el.remove(), kind === "bad" ? 6000 : 3000);
}

// ---- forms ----

let fieldSeq = 0;

// field renders a labelled input. opts: label, name, type, value, help,
// required, autocomplete, min, max, minlength, maxlength, placeholder,
// options ([[value, label]] for selects), disabled.
export function field(opts) {
  const id = "f" + ++fieldSeq;
  const helpId = id + "-help";
  const errId = id + "-err";
  const common = {
    id, name: opts.name, required: opts.required, disabled: opts.disabled,
    "aria-describedby": `${opts.help ? helpId : ""} ${errId}`.trim(),
  };
  let input;
  if (opts.type === "checkbox") {
    input = h("input", { ...common, type: "checkbox", checked: opts.value });
    return h("div", { class: "field field-check" }, input,
      h("div", null, h("label", { for: id }, opts.label),
        opts.help && h("span", { class: "help", id: helpId }, opts.help),
        h("span", { class: "error", id: errId })));
  }
  if (opts.type === "textarea") {
    input = h("textarea", { ...common, rows: opts.rows || 4, maxlength: opts.maxlength, placeholder: opts.placeholder });
    input.value = opts.value ?? "";
  } else if (opts.type === "select") {
    input = h("select", common, opts.options.map(([v, l, off]) => h("option", { value: v, disabled: !!off }, l)));
    input.value = opts.value ?? "";
  } else {
    input = h("input", {
      ...common, type: opts.type || "text", value: opts.value ?? "",
      autocomplete: opts.autocomplete || "off", min: opts.min, max: opts.max,
      minlength: opts.minlength, maxlength: opts.maxlength, placeholder: opts.placeholder,
      spellcheck: opts.type === "text" ? null : "false",
    });
  }
  return h("div", { class: "field" }, h("label", { for: id }, opts.label), input,
    opts.help && h("span", { class: "help", id: helpId }, opts.help),
    h("span", { class: "error", id: errId }));
}

// values reads a form into a plain object. Checkboxes become booleans and
// number inputs become numbers.
export function values(form) {
  const out = {};
  for (const el of form.elements) {
    if (!el.name || el.disabled) continue;
    if (el.type === "checkbox") out[el.name] = el.checked;
    else if (el.type === "number") out[el.name] = el.value === "" ? null : Number(el.value);
    else out[el.name] = el.value;
  }
  return out;
}

function clearErrors(form) {
  form.querySelectorAll(".field .error").forEach((e) => (e.textContent = ""));
  form.querySelectorAll("[aria-invalid]").forEach((e) => e.removeAttribute("aria-invalid"));
  const top = form.querySelector(".form-error");
  if (top) top.textContent = "";
}

// showError puts an API error next to its field, or at the top of the form.
export function showError(form, err) {
  const input = err.field && form.elements.namedItem(err.field);
  if (input && input.closest) {
    input.setAttribute("aria-invalid", "true");
    input.closest(".field").querySelector(".error").textContent = err.message;
    input.focus();
    return;
  }
  const top = form.querySelector(".form-error");
  if (top) top.textContent = err.message;
  else toast(err.message, "bad");
}

// bindForm runs handler(values) on submit, disabling the submit button while
// it runs and showing any error.
export function bindForm(form, handler) {
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    clearErrors(form);
    const btn = form.querySelector('button[type="submit"]');
    const label = btn && [...btn.childNodes];
    if (btn) { btn.disabled = true; btn.textContent = btn.dataset.busy || "Saving…"; }
    try {
      await handler(values(form));
    } catch (err) {
      if (err instanceof ApiError) showError(form, err);
      else { console.error(err); showError(form, new ApiError({ detail: "Unexpected error. See the browser console." })); }
    } finally {
      if (btn) { btn.disabled = false; btn.replaceChildren(...label); }
    }
  });
  return form;
}

// formError is the slot for errors that belong to no single field.
export const formError = () => h("div", { class: "form-error", role: "alert" });

// confirmPassword adds a client-side check that two password fields match.
export function passwordsMatch(form, a, b) {
  if (form.elements[a].value === form.elements[b].value) return true;
  showError(form, new ApiError({ field: b, detail: "The passwords do not match." }));
  return false;
}

// ---- dialogs ----

// openDialog shows a modal. build(close) returns the body content; size
// "wide" makes room for larger forms.
export function openDialog(title, build, size = "") {
  const dlg = h("dialog", { "aria-label": title, class: size });
  const close = () => dlg.close();
  dlg.append(
    h("div", { class: "dialog-head" }, h("h2", null, title),
      h("button", { class: "ghost small", type: "button", onclick: close, "aria-label": "Close" }, "✕")),
    h("div", { class: "dialog-body" }, build(close)));
  dlg.addEventListener("close", () => dlg.remove());
  document.body.append(dlg);
  dlg.showModal();
  const first = dlg.querySelector("input:not([disabled]), select");
  if (first) first.focus();
  return close;
}

// confirmAction asks before a destructive action. If requireText is set, the
// user must type it to enable the button.
export function confirmAction({ title, message, confirmLabel, requireText, action }) {
  openDialog(title, (close) => {
    const form = h("form", null,
      h("p", null, message),
      requireText && field({ label: `Type "${requireText}" to confirm`, name: "confirm", required: true }),
      formError(),
      h("div", { class: "form-actions" },
        h("button", { type: "button", onclick: close }, "Cancel"),
        h("button", { type: "submit", class: "danger solid", "data-busy": "Working…" }, confirmLabel)));
    return bindForm(form, async (v) => {
      if (requireText && v.confirm.trim() !== requireText) {
        throw new ApiError({ field: "confirm", detail: "The text does not match." });
      }
      await action();
      close();
    });
  });
}

// ---- formatting ----

const dateFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });
const dateTimeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

export const fmtDate = (s) => dateFmt.format(new Date(s));
export const fmtDateTime = (s) => dateTimeFmt.format(new Date(s));

export function fmtAgo(s) {
  const sec = Math.round((Date.now() - new Date(s)) / 1000);
  if (sec < 90) return "just now";
  const min = Math.round(sec / 60);
  if (min < 60) return `${min} minutes ago`;
  const hr = Math.round(min / 60);
  if (hr < 36) return `${hr} hours ago`;
  return fmtDate(s);
}

// describeAgent turns a user-agent string into "Firefox on Linux".
export function describeAgent(ua) {
  if (!ua) return "Unknown browser";
  const browser = /Edg\//.test(ua) ? "Edge" : /Firefox\//.test(ua) ? "Firefox"
    : /Chrome\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : /curl\//.test(ua) ? "curl" : "Browser";
  const os = /Windows/.test(ua) ? "Windows" : /Android/.test(ua) ? "Android"
    : /iPhone|iPad/.test(ua) ? "iOS" : /Mac OS X/.test(ua) ? "macOS" : /Linux/.test(ua) ? "Linux" : "";
  return os ? `${browser} on ${os}` : browser;
}

// ---- theme ----

// The work is done by theme.js, which also runs before the page paints.
export function getTheme() {
  return window.mdTheme ? window.mdTheme.getMode() : "system";
}

export function setTheme(t) {
  window.mdTheme?.setMode(t);
}

// Accents are the twenty tones of theme.js ([name, tone] pairs).
export const accents = () => window.mdTheme?.accents || [];
export const getAccent = () => window.mdTheme?.getAccent() || "Blue";
export function setAccent(name) {
  window.mdTheme?.setAccent(name);
}
// onColor is the text colour, white or near black, that reads on a tone.
export const onColor = (tone) => window.mdTheme?.onColor(tone) || "#ffffff";

// ---- passkeys (WebAuthn) ----

const b64urlToBytes = (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
const bytesToB64url = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");

// passkeysSupported reports whether this page can use passkeys at all.
export const passkeysSupported = () => !!window.PublicKeyCredential && window.isSecureContext;

// passkeysUnavailableReason explains, in words for the user, why not.
export function passkeysUnavailableReason() {
  if (!window.isSecureContext) {
    return "Passkeys need a secure connection: open MailDaemon over HTTPS at its domain name (or at localhost). This page is plain HTTP.";
  }
  if (!window.PublicKeyCredential) return "This browser does not support passkeys.";
  return "";
}

function passkeyError(err) {
  if (err && err.name === "NotAllowedError") return new ApiError({ detail: "The passkey request was cancelled or timed out." });
  if (err && err.name === "InvalidStateError") return new ApiError({ detail: "This passkey is already registered for your account." });
  if (err && err.name === "SecurityError") return new ApiError({ detail: "The browser refused the passkey for this address. Open MailDaemon at its domain name over HTTPS, or ask an administrator to check Public address in System settings." });
  return err instanceof ApiError ? err : new ApiError({ detail: (err && err.message) || "The passkey request failed." });
}

// createPasskey runs navigator.credentials.create with server options.
export async function createPasskey(pk) {
  const opts = {
    ...pk,
    challenge: b64urlToBytes(pk.challenge),
    user: { ...pk.user, id: b64urlToBytes(pk.user.id) },
    excludeCredentials: (pk.excludeCredentials || []).map((c) => ({ ...c, id: b64urlToBytes(c.id) })),
  };
  let cred;
  try { cred = await navigator.credentials.create({ publicKey: opts }); } catch (err) { throw passkeyError(err); }
  return {
    id: cred.id, rawId: bytesToB64url(cred.rawId), type: cred.type,
    response: {
      clientDataJSON: bytesToB64url(cred.response.clientDataJSON),
      attestationObject: bytesToB64url(cred.response.attestationObject),
    },
  };
}

// getPasskey runs navigator.credentials.get with server options.
export async function getPasskey(pk) {
  const opts = {
    ...pk,
    challenge: b64urlToBytes(pk.challenge),
    allowCredentials: (pk.allowCredentials || []).map((c) => ({ ...c, id: b64urlToBytes(c.id) })),
  };
  let cred;
  try { cred = await navigator.credentials.get({ publicKey: opts }); } catch (err) { throw passkeyError(err); }
  const r = cred.response;
  return {
    id: cred.id, rawId: bytesToB64url(cred.rawId), type: cred.type,
    response: {
      clientDataJSON: bytesToB64url(r.clientDataJSON),
      authenticatorData: bytesToB64url(r.authenticatorData),
      signature: bytesToB64url(r.signature),
      userHandle: r.userHandle ? bytesToB64url(r.userHandle) : "",
    },
  };
}
