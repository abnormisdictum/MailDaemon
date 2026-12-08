// Formatting and small helpers shared by the mail modules.
import { h, fmtDateTime } from "../lib.js";

export function fmtSize(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10240 ? 1 : 0)} KB`;
  return `${(n / 1048576).toFixed(1)} MB`;
}

export function fmtShort(s) {
  const d = new Date(s);
  const now = new Date();
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  if (d.getFullYear() === now.getFullYear()) return d.toLocaleDateString(undefined, { day: "numeric", month: "short" });
  return d.toLocaleDateString(undefined, { dateStyle: "medium" });
}

export const plural = (n, one, many = one + "s") => `${n.toLocaleString()} ${n === 1 ? one : many}`;

export const ROLE_ORDER = { inbox: 0, drafts: 1, sent: 2, archive: 3, junk: 4, trash: 5, "": 6 };

export const ROLE_ICON = {
  inbox: "inbox", drafts: "file-document-edit-outline", sent: "send-outline", archive: "archive-outline",
  junk: "alert-octagon-outline", trash: "delete-outline", all: "email-multiple-outline",
};

// folderLabel is the name shown for a folder: its last path segment.
export function folderLabel(m) {
  if (!m) return "";
  if (m.role === "inbox") return "Inbox";
  if (!m.delimiter) return m.name;
  const parts = m.name.split(m.delimiter);
  return parts[parts.length - 1] || m.name;
}

// folderPath is the full name, for menus where the tree is not shown.
export const folderPath = (m) => (m.role === "inbox" ? "Inbox" : m.name);

// folderTree sorts an account's folders into a tree: special folders first,
// then by name, children under their parents.
export function folderTree(boxes) {
  const byName = new Map(boxes.map((b) => [b.name, b]));
  const parentOf = (b) => {
    if (!b.delimiter) return null;
    const i = b.name.lastIndexOf(b.delimiter);
    return i > 0 ? byName.get(b.name.slice(0, i)) || null : null;
  };
  const kids = new Map();
  const roots = [];
  for (const b of boxes) {
    const p = parentOf(b);
    if (p) { if (!kids.has(p.id)) kids.set(p.id, []); kids.get(p.id).push(b); } else roots.push(b);
  }
  const order = (x, y) => (ROLE_ORDER[x.role] ?? 6) - (ROLE_ORDER[y.role] ?? 6) || x.name.localeCompare(y.name);
  const out = [];
  const walk = (list, depth) => list.sort(order).forEach((b) => { out.push({ box: b, depth }); walk(kids.get(b.id) || [], depth + 1); });
  walk(roots, 0);
  return out;
}

export function addrs(m, field) {
  return (m.addresses || []).filter((a) => a.field === field)
    .map((a) => (a.name && a.address ? `${a.name} <${a.address}>` : a.name || a.address)).join(", ");
}

export const sender = (m) => m.from_name || m.from_address || "(no sender)";
export const subjectOf = (m) => m.subject || "(no subject)";

export function toBase64(blob) {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(String(r.result).split(",", 2)[1] || "");
    r.onerror = () => reject(r.error);
    r.readAsDataURL(blob);
  });
}

export const IMPORTANCE = [
  [1, "High importance", "chevron-double-up"],
  [0, "Normal importance", "equal"],
  [-1, "Low importance", "chevron-double-down"],
];

export function aiNote(model) {
  return h("p", { class: "muted small" }, `Written by AI (${model}). It can be wrong; check important details in the messages.`);
}

export function tagChip(tag, onclick) {
  return onclick
    ? h("button", { type: "button", class: "tag-chip", title: `Show messages tagged “${tag}”`, onclick }, tag)
    : h("span", { class: "tag-chip" }, tag);
}

export function quote(m) {
  return `\n\nOn ${fmtDateTime(m.header_date || m.date)}, ${m.from_name || m.from_address} wrote:\n` +
    (m.text_body || "").split("\n").map((l) => "> " + l).join("\n");
}

// load and save small view preferences in this browser.
export function loadPref(key, fallback) {
  try { const v = JSON.parse(localStorage.getItem(key)); return v ?? fallback; } catch { return fallback; }
}
export function savePref(key, value) {
  try { localStorage.setItem(key, JSON.stringify(value)); } catch { /* per-session only */ }
}
