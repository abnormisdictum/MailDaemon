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

// ---- conversations ----

const REPLY_PREFIX = /^\s*(re|fwd?|fw|aw|wg|sv|vs|antw|tr|rv)(\[\d+\])?\s*:\s*/i;

// baseSubject is a subject without Re:/Fwd: prefixes, for matching a reply
// to the message it answers.
export function baseSubject(s) {
  let t = s || "";
  for (;;) {
    const n = t.replace(REPLY_PREFIX, "");
    if (n === t) break;
    t = n;
  }
  return t.trim().replace(/\s+/g, " ").toLowerCase();
}

const isReply = (s) => REPLY_PREFIX.test(s || "");

function messageIds(s) {
  if (!s) return [];
  const found = [...s.matchAll(/<([^<>\s]+)>/g)].map((m) => m[1].toLowerCase());
  return found.length ? found : s.split(/\s+/).filter(Boolean).map((x) => x.toLowerCase());
}

// buildThreads groups messages into conversations, as mail programs do: two
// messages naming the same message in their Message-ID, In-Reply-To or
// References headers are in one thread, even when that message is not in the
// list; and a reply with the same subject as another message of the account
// joins it when the headers are missing. Each thread lists its messages in
// the order of the list, and threads keep the order of their first message.
export function buildThreads(list) {
  const parent = list.map((_, i) => i);
  const find = (i) => { while (parent[i] !== i) { parent[i] = parent[parent[i]]; i = parent[i]; } return i; };
  const union = (a, b) => { const x = find(a), y = find(b); if (x !== y) parent[Math.max(x, y)] = Math.min(x, y); };

  const firstWith = new Map();
  list.forEach((m, i) => {
    const names = new Set([...messageIds(m.message_id), ...messageIds(m.in_reply_to), ...messageIds(m.references)]);
    for (const n of names) {
      if (firstWith.has(n)) union(i, firstWith.get(n)); else firstWith.set(n, i);
    }
  });

  const bySubject = new Map();
  list.forEach((m, i) => {
    const key = baseSubject(m.subject);
    if (!key) return;
    const k = `${m.account_id}\u0000${key}`;
    if (!bySubject.has(k)) bySubject.set(k, []);
    bySubject.get(k).push(i);
  });
  for (const group of bySubject.values()) {
    const replies = group.filter((i) => isReply(list[i].subject));
    if (group.length < 2 || !replies.length) continue;
    for (const r of replies) union(r, group[0]);
    const original = group.find((i) => !isReply(list[i].subject));
    if (original !== undefined) union(original, replies[0]);
  }

  const order = [];
  const groups = new Map();
  list.forEach((m, i) => {
    const root = find(i);
    if (!groups.has(root)) { groups.set(root, []); order.push(root); }
    groups.get(root).push(m);
  });
  return order.map((r) => ({ messages: groups.get(r), head: groups.get(r)[0] }));
}
